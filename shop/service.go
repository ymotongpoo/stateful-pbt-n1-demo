// SPDX-FileCopyrightText: 2026 Yoshi Yamaguchi
// SPDX-License-Identifier: Apache-2.0

package shop

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
)

var instance atomic.Uint64

type Service struct {
	db           *sql.DB
	ctx          context.Context
	counter      *connector
	mu           sync.Mutex
	clock        Clock
	last         Statements
	run          string
	seq, request int
}

func Open(dsn string, clock Clock) (*Service, error) {
	cfg, e := pgx.ParseConfig(dsn)
	if e != nil {
		return nil, e
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	c := &connector{inner: stdlib.GetConnector(*cfg, stdlib.OptionShouldPing(func(context.Context, stdlib.ShouldPingParams) bool { return false }))}
	db := sql.OpenDB(c)
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	s := &Service{db: db, counter: c, clock: clock, run: fmt.Sprintf("p%ds%d", os.Getpid(), instance.Add(1))}
	if e = db.Ping(); e != nil {
		db.Close()
		return nil, e
	}
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS customers(id serial PRIMARY KEY,name text NOT NULL,address_id int)`,
		`CREATE TABLE IF NOT EXISTS addresses(id serial PRIMARY KEY,customer_id int NOT NULL,line text NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS products(id serial PRIMARY KEY,name text NOT NULL,price_cents bigint NOT NULL,archived boolean NOT NULL DEFAULT false)`,
		`CREATE TABLE IF NOT EXISTS orders(id serial PRIMARY KEY,customer_id int NOT NULL,status text NOT NULL,imported boolean NOT NULL,total_cents bigint,created_clock bigint NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS order_items(id serial PRIMARY KEY,order_id int NOT NULL,product_id int NOT NULL,quantity int NOT NULL)`,
	} {
		if _, e = db.Exec(q); e != nil {
			db.Close()
			return nil, e
		}
	}
	return s, nil
}
func (s *Service) Close() error { return s.db.Close() }
func (s *Service) Reset() error { return s.ResetContext(context.Background()) }
func (s *Service) ResetContext(ctx context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, e := s.db.ExecContext(ctx, `TRUNCATE customers,addresses,products,orders,order_items RESTART IDENTITY CASCADE`)
	s.clock.Reset()
	s.seq++
	s.request = 0
	return e
}
func (s *Service) Last() Statements { s.mu.Lock(); defer s.mu.Unlock(); return s.last }
func (s *Service) requestContext() context.Context {
	if s.ctx == nil {
		return context.Background()
	}
	return s.ctx
}
func (s *Service) mark(label string) error {
	c, e := s.db.Conn(s.requestContext())
	if e != nil {
		return e
	}
	defer c.Close()
	return c.Raw(func(x any) error { return x.(*countConn).marker(s.requestContext(), "SELECT '"+label+"'") })
}
func (s *Service) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ctx = r.Context()
	defer func() { s.ctx = nil }()
	s.request++
	key := fmt.Sprintf("req:%s:%d:%d", s.run, s.seq, s.request)
	s.last = Statements{ByTable: map[string]int{}, SQL: []string{}, Marker: key}
	if e := s.mark(key + ":begin"); e != nil {
		http.Error(w, "HARNESS_ERROR", 500)
		return
	}
	s.counter.current = &s.last
	rec := httptest.NewRecorder()
	func() {
		defer func() {
			if recover() != nil {
				rec = httptest.NewRecorder()
				http.Error(rec, "HARNESS_ERROR", 500)
			}
		}()
		s.handle(rec, r)
	}()
	s.counter.current = nil
	if e := s.mark(key + ":end"); e != nil {
		http.Error(w, "HARNESS_ERROR", 500)
		return
	}
	for k, v := range rec.Header() {
		w.Header()[k] = v
	}
	w.WriteHeader(rec.Code)
	_, _ = w.Write(rec.Body.Bytes())
}
func (s *Service) query(q string, a ...any) *sql.Rows {
	x, e := s.db.QueryContext(s.requestContext(), q, a...)
	if e != nil {
		panic(e)
	}
	return x
}
func scan(rows *sql.Rows, a ...any) {
	if e := rows.Scan(a...); e != nil {
		panic(e)
	}
}
func done(rows *sql.Rows) {
	e := rows.Err()
	rows.Close()
	if e != nil {
		panic(e)
	}
}
func (s *Service) exec(q string, a ...any) {
	if _, e := s.db.ExecContext(s.requestContext(), q, a...); e != nil {
		panic(e)
	}
}
func (s *Service) id(q string, a ...any) int {
	var id int
	if e := s.db.QueryRowContext(s.requestContext(), q, a...).Scan(&id); e != nil {
		panic(e)
	}
	return id
}
func (s *Service) exists(table string, id int) bool {
	rows := s.query("SELECT id FROM "+table+" WHERE id=$1", id)
	defer rows.Close()
	ok := rows.Next()
	done(rows)
	return ok
}
func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}
func body(r *http.Request, v any) bool {
	d := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil {
		return false
	}
	return d.Decode(new(any)) == io.EOF
}
func validStatus(s string) bool { return s == "open" || s == "paid" || s == "shipped" }
func (s *Service) handle(w http.ResponseWriter, r *http.Request) {
	path := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	m := r.Method
	bad := func() { reply(w, 400, nil) }
	missing := func() { reply(w, 404, nil) }
	conflict := func() { reply(w, 409, nil) }
	if !knownRoute(m, path) {
		missing()
		return
	}
	id := 0
	if len(path) > 1 && path[0] != "admin" {
		var e error
		id, e = strconv.Atoi(path[1])
		if e != nil {
			missing()
			return
		}
	}
	if m == "GET" {
		if r.URL.Path == "/orders" {
			status := r.URL.Query().Get("status")
			limit := 50
			if v, ok := r.URL.Query()["limit"]; ok && v[0] != "" {
				var e error
				limit, e = strconv.Atoi(v[0])
				if e != nil {
					bad()
					return
				}
			}
			if (status != "" && !validStatus(status)) || limit < 1 || limit > 200 {
				bad()
				return
			}
			reply(w, 200, s.list(0, status, limit, nil))
			return
		}
		if len(path) == 3 && path[0] == "customers" && path[2] == "orders" {
			rows := s.query("SELECT id,name,address_id FROM customers WHERE id=$1", id)
			defer rows.Close()
			c := customerRow{}
			if !rows.Next() {
				done(rows)
				missing()
				return
			}
			scan(rows, &c.ID, &c.Name, &c.addressID)
			done(rows)
			reply(w, 200, s.list(id, "", 0, &c))
			return
		}
		missing()
		return
	}
	if m == "POST" && r.URL.Path == "/customers" {
		var b struct {
			Name    *string `json:"name"`
			Address *string `json:"address"`
		}
		if !body(r, &b) || b.Name == nil || nul(b.Name) || nul(b.Address) {
			bad()
			return
		}
		s.clock.Next()
		cid := s.id("INSERT INTO customers(name) VALUES($1) RETURNING id", *b.Name)
		if b.Address != nil {
			aid := s.id("INSERT INTO addresses(customer_id,line) VALUES($1,$2) RETURNING id", cid, *b.Address)
			s.exec("UPDATE customers SET address_id=$1 WHERE id=$2", aid, cid)
		}
		reply(w, 201, map[string]int{"id": cid})
		return
	}
	if m == "POST" && r.URL.Path == "/products" {
		var b struct {
			Name  *string `json:"name"`
			Price *int    `json:"price_cents"`
		}
		if !body(r, &b) || b.Name == nil || b.Price == nil || nul(b.Name) {
			bad()
			return
		}
		s.clock.Next()
		pid := s.id("INSERT INTO products(name,price_cents) VALUES($1,$2) RETURNING id", *b.Name, *b.Price)
		reply(w, 201, map[string]int{"id": pid})
		return
	}
	if len(path) == 3 && path[0] == "customers" && path[2] == "address" && (m == "PUT" || m == "DELETE") {
		var line string
		if m == "PUT" {
			var b struct {
				Line *string `json:"line"`
			}
			if !body(r, &b) || b.Line == nil || nul(b.Line) {
				bad()
				return
			}
			line = *b.Line
		}
		if !s.exists("customers", id) {
			missing()
			return
		}
		s.clock.Next()
		s.exec("DELETE FROM addresses WHERE customer_id=$1", id)
		if m == "PUT" {
			aid := s.id("INSERT INTO addresses(customer_id,line) VALUES($1,$2) RETURNING id", id, line)
			s.exec("UPDATE customers SET address_id=$1 WHERE id=$2", aid, id)
		}
		reply(w, 204, nil)
		return
	}
	if len(path) == 2 && path[0] == "products" && m == "DELETE" {
		if !s.exists("products", id) {
			missing()
			return
		}
		s.clock.Next()
		s.exec("UPDATE products SET archived=true WHERE id=$1", id)
		reply(w, 204, nil)
		return
	}
	if m == "POST" && (r.URL.Path == "/orders" || r.URL.Path == "/admin/import") {
		imported := path[0] == "admin"
		var cid int
		status := "open"
		items := []ItemInput{}
		if imported {
			var b struct {
				CustomerID *int        `json:"customer_id"`
				Status     string      `json:"status"`
				Items      []ItemInput `json:"items"`
			}
			if !body(r, &b) || b.CustomerID == nil || !validStatus(b.Status) || b.Items == nil || len(b.Items) > 5 || !validItems(b.Items) {
				bad()
				return
			}
			cid, status, items = *b.CustomerID, b.Status, b.Items
		} else {
			var b struct {
				CustomerID *int `json:"customer_id"`
			}
			if !body(r, &b) || b.CustomerID == nil {
				bad()
				return
			}
			cid = *b.CustomerID
		}
		if !s.exists("customers", cid) {
			missing()
			return
		}
		if code := s.checkProducts(items); code != 0 {
			reply(w, code, nil)
			return
		}
		clk := s.clock.Next()
		var total any = 0
		if imported {
			total = nil
		}
		oid := s.id("INSERT INTO orders(customer_id,status,imported,total_cents,created_clock) VALUES($1,$2,$3,$4,$5) RETURNING id", cid, status, imported, total, clk)
		itemIDs := s.add(oid, items)
		if imported {
			reply(w, 201, map[string]any{"id": oid, "item_ids": itemIDs})
		} else {
			reply(w, 201, map[string]int{"id": oid})
		}
		return
	}
	if len(path) >= 3 && path[0] == "orders" {
		var items []ItemInput
		status := ""
		itemID := 0
		switch {
		case len(path) == 3 && path[2] == "items" && m == "POST":
			var b struct {
				Items []ItemInput `json:"items"`
			}
			if !body(r, &b) || len(b.Items) < 1 || len(b.Items) > 5 || !validItems(b.Items) {
				bad()
				return
			}
			items = b.Items
		case len(path) == 3 && path[2] == "status" && m == "POST":
			var b struct {
				Status string `json:"status"`
			}
			if !body(r, &b) || !validStatus(b.Status) {
				bad()
				return
			}
			status = b.Status
		case len(path) == 4 && path[2] == "items" && m == "DELETE":
			var e error
			itemID, e = strconv.Atoi(path[3])
			if e != nil {
				missing()
				return
			}
		default:
			missing()
			return
		}
		rows := s.query("SELECT imported FROM orders WHERE id=$1", id)
		defer rows.Close()
		var imported bool
		if !rows.Next() {
			done(rows)
			missing()
			return
		}
		scan(rows, &imported)
		done(rows)
		if imported {
			conflict()
			return
		}
		if len(items) > 0 {
			if code := s.checkProducts(items); code != 0 {
				reply(w, code, nil)
				return
			}
			s.clock.Next()
			itemIDs := s.add(id, items)
			s.updateTotal(id)
			reply(w, 201, map[string]any{"item_ids": itemIDs})
			return
		}
		if status != "" {
			s.clock.Next()
			s.exec("UPDATE orders SET status=$1 WHERE id=$2", status, id)
			reply(w, 204, nil)
			return
		}
		rows = s.query("SELECT id FROM order_items WHERE id=$1 AND order_id=$2", itemID, id)
		defer rows.Close()
		ok := rows.Next()
		done(rows)
		if !ok {
			missing()
			return
		}
		s.clock.Next()
		s.exec("DELETE FROM order_items WHERE id=$1", itemID)
		s.updateTotal(id)
		reply(w, 204, nil)
		return
	}
	missing()
}
func validItems(xs []ItemInput) bool {
	for _, x := range xs {
		if x.Quantity < 1 || x.Quantity > 99 {
			return false
		}
	}
	return true
}
func (s *Service) checkProducts(xs []ItemInput) int {
	for _, x := range xs {
		rows := s.query("SELECT archived FROM products WHERE id=$1", x.ProductID)
		defer rows.Close()
		var a bool
		if !rows.Next() {
			done(rows)
			return 404
		}
		scan(rows, &a)
		done(rows)
		if a {
			return 409
		}
	}
	return 0
}
func (s *Service) add(id int, xs []ItemInput) []int {
	ids := make([]int, 0, len(xs))
	for _, x := range xs {
		ids = append(ids, s.id("INSERT INTO order_items(order_id,product_id,quantity) VALUES($1,$2,$3) RETURNING id", id, x.ProductID, x.Quantity))
	}
	return ids
}
func (s *Service) updateTotal(id int) {
	s.exec("UPDATE orders SET total_cents=(SELECT COALESCE(SUM(i.quantity*p.price_cents),0) FROM order_items i JOIN products p ON p.id=i.product_id WHERE i.order_id=$1) WHERE id=$1", id)
}

func nul(s *string) bool { return s != nil && strings.ContainsRune(*s, 0) }

func knownRoute(m string, p []string) bool {
	if len(p) == 1 {
		return (m == "POST" && (p[0] == "customers" || p[0] == "products" || p[0] == "orders")) || (m == "GET" && p[0] == "orders")
	}
	if len(p) == 2 {
		return (m == "POST" && p[0] == "admin" && p[1] == "import") || (m == "DELETE" && p[0] == "products")
	}
	if len(p) == 3 {
		return (p[0] == "customers" && ((p[2] == "address" && (m == "PUT" || m == "DELETE")) || (p[2] == "orders" && m == "GET"))) || (p[0] == "orders" && m == "POST" && (p[2] == "items" || p[2] == "status"))
	}
	return len(p) == 4 && p[0] == "orders" && p[2] == "items" && m == "DELETE"
}
