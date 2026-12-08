// SPDX-FileCopyrightText: 2026 Yoshi Yamaguchi
// SPDX-License-Identifier: Apache-2.0

package shop

import (
	"database/sql"
	"sort"
	"strconv"
	"strings"
)

type customerRow struct {
	Customer
	addressID sql.NullInt64
}
type orderRow struct {
	Order
	cid    int
	stored sql.NullInt64
}
type itemRow struct{ ID, oid, pid, qty int }

func keys[V any](m map[int]V) []int {
	r := make([]int, 0, len(m))
	for k := range m {
		r = append(r, k)
	}
	sort.Ints(r)
	return r
}
func in(ids []int) string {
	a := make([]string, len(ids))
	for i, id := range ids {
		a[i] = strconv.Itoa(id)
	}
	return "(" + strings.Join(a, ",") + ")"
}
func batches(ids []int, f func([]int)) {
	for len(ids) > 0 {
		n := min(20, len(ids))
		f(ids[:n])
		ids = ids[n:]
	}
}
func (s *Service) list(cid int, status string, limit int, existing *customerRow) []Order {
	q := "SELECT id,customer_id,status,imported,total_cents FROM orders WHERE true"
	if cid > 0 {
		q += " AND customer_id=" + strconv.Itoa(cid)
	}
	if status != "" {
		q += " AND status='" + status + "'"
	}
	q += " ORDER BY created_clock DESC,id DESC"
	if limit > 0 {
		q += " LIMIT " + strconv.Itoa(limit)
	}
	rows := s.query(q)
	defer rows.Close()
	orders := []orderRow{}
	cs := map[int]customerRow{}
	os := map[int]bool{}
	for rows.Next() {
		o := orderRow{}
		scan(rows, &o.ID, &o.cid, &o.Status, &o.Imported, &o.stored)
		o.Items = []Item{}
		orders = append(orders, o)
		cs[o.cid] = customerRow{}
		os[o.ID] = true
	}
	done(rows)
	if existing != nil {
		if len(cs) > 0 {
			cs[cid] = *existing
		}
	} else {
		batches(keys(cs), func(ids []int) {
			rows := s.query("SELECT id,name,address_id FROM customers WHERE id IN " + in(ids) + " ORDER BY id")
			defer rows.Close()
			for rows.Next() {
				c := customerRow{}
				scan(rows, &c.ID, &c.Name, &c.addressID)
				cs[c.ID] = c
			}
			done(rows)
		})
	}
	addresses := map[int]string{}
	batches(keys(cs), func(ids []int) {
		rows := s.query("SELECT customer_id,line FROM addresses WHERE customer_id IN " + in(ids) + " ORDER BY id")
		defer rows.Close()
		for rows.Next() {
			var id int
			var line string
			scan(rows, &id, &line)
			addresses[id] = line
		}
		done(rows)
	})
	for _, id := range keys(cs) {
		c := cs[id]
		if a, ok := addresses[id]; ok {
			c.Address = &a
		} else if Variant == "d2" && c.addressID.Valid {
			rows := s.query("SELECT line FROM addresses WHERE id=$1", c.addressID.Int64)
			defer rows.Close()
			for rows.Next() {
				var line string
				scan(rows, &line)
				c.Address = &line
			}
			done(rows)
		}
		cs[id] = c
	}
	items := []itemRow{}
	ps := map[int]Product{}
	batches(keys(os), func(ids []int) {
		rows := s.query("SELECT id,order_id,product_id,quantity FROM order_items WHERE order_id IN " + in(ids) + " ORDER BY id")
		defer rows.Close()
		for rows.Next() {
			x := itemRow{}
			scan(rows, &x.ID, &x.oid, &x.pid, &x.qty)
			items = append(items, x)
			ps[x.pid] = Product{}
		}
		done(rows)
	})
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	load := func(ids []int) {
		rows := s.query("SELECT id,name,price_cents,archived FROM products WHERE id IN " + in(ids) + " ORDER BY id")
		defer rows.Close()
		for rows.Next() {
			p := Product{}
			scan(rows, &p.ID, &p.Name, &p.PriceCents, &p.Archived)
			ps[p.ID] = p
		}
		done(rows)
	}
	ids := keys(ps)
	if Variant == "d4" { // Only the first page is materialized; a miss falls back per product.
		first := ids[:min(20, len(ids))]
		if len(first) > 0 {
			load(first)
		}
		for _, id := range ids {
			if ps[id].ID == 0 {
				load([]int{id})
			}
		}
	} else {
		batches(ids, load)
	}
	byOrder := map[int][]Item{}
	for _, x := range items {
		p := ps[x.pid]
		if Variant == "d1" && p.Archived {
			rows := s.query("SELECT id,name,price_cents,archived FROM products WHERE id=$1", p.ID)
			defer rows.Close()
			if rows.Next() {
				scan(rows, &p.ID, &p.Name, &p.PriceCents, &p.Archived)
			}
			done(rows)
		}
		byOrder[x.oid] = append(byOrder[x.oid], Item{ID: x.ID, Quantity: x.qty, Product: p})
	}
	out := []Order{}
	for _, o := range orders {
		o.Customer = cs[o.cid].Customer
		if a := byOrder[o.ID]; a != nil {
			o.Items = a
		}
		if o.Imported {
			if Variant == "d3" {
				rows := s.query("SELECT product_id,quantity FROM order_items WHERE order_id=$1 ORDER BY id", o.ID)
				defer rows.Close()
				for rows.Next() {
					var pid, qty int
					scan(rows, &pid, &qty)
					o.TotalCents += ps[pid].PriceCents * qty
				}
				done(rows)
			} else {
				for _, it := range o.Items {
					o.TotalCents += it.Quantity * it.Product.PriceCents
				}
			}
		} else {
			o.TotalCents = int(o.stored.Int64)
		}
		out = append(out, o.Order)
	}
	return out
}
