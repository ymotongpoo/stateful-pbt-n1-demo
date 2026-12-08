// SPDX-FileCopyrightText: 2026 Yoshi Yamaguchi
// SPDX-License-Identifier: Apache-2.0

// Package demo_test checks the performance contract of the shop service
// (API.md, "Performance contract") with a stateful property: after every
// write, GET /orders must stay within its SQL budget, table by table.
//
// The service and its four planted bugs come from the experiment behind
// the talk. Select a version with a build tag: none for the normal service,
// or one of d1, d2, d3 and d4.
package demo_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"

	"go.ymotongpoo.com/pbt"

	"github.com/ymotongpoo/stateful-pbt-n1-demo/shop"
)

// client runs the service in the test process and sends it HTTP requests.
// The service counts the SQL statements of each request by table.
type client struct {
	svc *shop.Service
	srv *httptest.Server
	// mostProducts is the largest number of distinct products that one
	// GET /orders returned in the current case.
	mostProducts int
}

func newClient(t *testing.T) *client {
	t.Helper()
	svc, err := shop.Open(os.Getenv("SHOP_DSN"), &shop.LogicalClock{})
	if err != nil {
		t.Fatalf("open the service: %v (set SHOP_DSN, see README.md)", err)
	}
	srv := httptest.NewServer(svc)
	t.Cleanup(func() { srv.Close(); svc.Close() })
	return &client{svc: svc, srv: srv}
}

// reset empties the database and restarts the ids and the logical clock.
func (c *client) reset() error { return c.svc.Reset() }

// do sends one request and decodes a JSON response into out.
func (c *client) do(method, path string, in, out any) (int, error) {
	body, err := json.Marshal(in)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequest(method, c.srv.URL+path, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	data, err := io.ReadAll(res.Body)
	if err != nil || out == nil || res.StatusCode >= 300 {
		return res.StatusCode, err
	}
	return res.StatusCode, json.Unmarshal(data, out)
}

// listOrders sends GET /orders and returns the response with the number of
// SQL statements that the service sent for it, by table.
func (c *client) listOrders() ([]shop.Order, map[string]int, error) {
	var orders []shop.Order
	if status, err := c.do("GET", "/orders?limit=200", nil, &orders); status != 200 || err != nil {
		return nil, nil, fmt.Errorf("GET /orders: status %d, %v", status, err)
	}
	_, _, P := keys(orders)
	c.mostProducts = max(c.mostProducts, P)
	return orders, c.svc.Last().ByTable, nil
}

// snippet: budget
// overBudget compares the SQL statements of one GET /orders with the budget
// of API.md. For n keys of a table, the service may send ceil(n/20)
// statements, because it reads 20 keys a batch. The keys are counted from
// the response itself.
func overBudget(orders []shop.Order, statements map[string]int) error {
	O, C, P := keys(orders)
	for _, b := range []struct {
		table string
		limit int
	}{{"orders", 1}, {"customers", batches(C)}, {"addresses", batches(C)},
		{"order_items", batches(O)}, {"products", batches(P)}} {
		if statements[b.table] > b.limit {
			return fmt.Errorf("GET /orders sent %d statements on %s, budget %d (orders=%d customers=%d products=%d)",
				statements[b.table], b.table, b.limit, O, C, P)
		}
	}
	return nil
}

func batches(n int) int { return (n + 19) / 20 }

// keys counts the orders, the distinct customers and the distinct products
// of a response.
func keys(orders []shop.Order) (O, C, P int) {
	customers, products := map[int]bool{}, map[int]bool{}
	for _, o := range orders {
		customers[o.Customer.ID] = true
		for _, it := range o.Items {
			products[it.Product.ID] = true
		}
	}
	return len(orders), len(customers), len(products)
}

// snippet: end

// model is what the test believes exists. It holds results as pbt.Var,
// symbolic names for the ids that the service returns when a command runs.
type model struct {
	customers []pbt.Var
	addressed []pbt.Var // customers with an address
	products  []pbt.Var
	archived  []pbt.Var
	orders    []pbt.Var // orders created through the API; imported ones are read-only
}

func (m *model) active() []pbt.Var {
	return slices.DeleteFunc(slices.Clone(m.products), func(p pbt.Var) bool { return slices.Contains(m.archived, p) })
}

// reply is what a command returns: the HTTP status, and the id of what it
// created, if any.
type reply struct{ ID, Status int }

func (r reply) String() string {
	if r.ID == 0 {
		return fmt.Sprint(r.Status)
	}
	return fmt.Sprintf("%d id=%d", r.Status, r.ID)
}
func (r reply) GoString() string { return r.String() }

func id(env pbt.Env, v pbt.Var) int { return pbt.Resolve[reply](env, v).ID }

func status(want int) func(pbt.Env, any) error {
	return func(_ pbt.Env, got any) error {
		if s := got.(reply).Status; s != want {
			return fmt.Errorf("status %d, want %d", s, want)
		}
		return nil
	}
}

func items(env pbt.Env, ps []pbt.Var) []shop.ItemInput {
	in := make([]shop.ItemInput, len(ps))
	for i, p := range ps {
		in[i] = shop.ItemInput{ProductID: id(env, p), Quantity: 1}
	}
	return in
}

// ordersProperty is the stateful property. The commands close over the
// model and the client. With targeted set, each case also reports the
// largest number of distinct products in one response, and pbt searches
// for cases that raise it.
func ordersProperty(c *client, targeted bool) pbt.Property {
	return func(t *pbt.T) {
		if err := c.reset(); err != nil {
			t.Fatalf("reset: %v", err)
		}
		c.mostProducts = 0
		var m model

		// snippet: archive
		archiveProduct := func() pbt.CommandGen {
			return pbt.Map(pbt.SampledFrom(m.active()), func(p pbt.Var) pbt.Command {
				return pbt.Command{
					Name: "ArchiveProduct", Args: []any{p},
					Pre: func() bool { return slices.Contains(m.active(), p) },
					Run: func(env pbt.Env) any {
						s, _ := c.do("DELETE", fmt.Sprintf("/products/%d", id(env, p)), nil, nil)
						return reply{Status: s}
					},
					Next: func(pbt.Var) { m.archived = append(m.archived, p) },
					Post: status(204),
				}
			})
		}
		// snippet: end

		createCustomer := pbt.Map(pbt.Bool(), func(address bool) pbt.Command {
			return pbt.Command{
				Name: "CreateCustomer", Args: []any{address},
				Run: func(pbt.Env) any {
					var line *string
					if address {
						l := "1 Main St"
						line = &l
					}
					var r reply
					r.Status, _ = c.do("POST", "/customers", map[string]any{"name": "Ada", "address": line}, &r)
					return r
				},
				Next: func(v pbt.Var) {
					m.customers = append(m.customers, v)
					if address {
						m.addressed = append(m.addressed, v)
					}
				},
				Post: status(201),
			}
		})
		deleteAddress := func() pbt.CommandGen {
			return pbt.Map(pbt.SampledFrom(m.addressed), func(cu pbt.Var) pbt.Command {
				return pbt.Command{
					Name: "DeleteAddress", Args: []any{cu},
					Pre: func() bool { return slices.Contains(m.addressed, cu) },
					Run: func(env pbt.Env) any {
						s, _ := c.do("DELETE", fmt.Sprintf("/customers/%d/address", id(env, cu)), nil, nil)
						return reply{Status: s}
					},
					Next: func(pbt.Var) {
						m.addressed = slices.DeleteFunc(m.addressed, func(v pbt.Var) bool { return v == cu })
					},
					Post: status(204),
				}
			})
		}
		createProduct := pbt.Just(pbt.Command{
			Name: "CreateProduct",
			Run: func(pbt.Env) any {
				var r reply
				r.Status, _ = c.do("POST", "/products", map[string]any{"name": "Tea", "price_cents": 450}, &r)
				return r
			},
			Next: func(v pbt.Var) { m.products = append(m.products, v) },
			Post: status(201),
		})
		createOrder := func() pbt.CommandGen {
			return pbt.Map(pbt.SampledFrom(m.customers), func(cu pbt.Var) pbt.Command {
				return pbt.Command{
					Name: "CreateOrder", Args: []any{cu},
					Pre: func() bool { return slices.Contains(m.customers, cu) },
					Run: func(env pbt.Env) any {
						var r reply
						r.Status, _ = c.do("POST", "/orders", map[string]int{"customer_id": id(env, cu)}, &r)
						return r
					},
					Next: func(v pbt.Var) { m.orders = append(m.orders, v) },
					Post: status(201),
				}
			})
		}
		addItems := func() pbt.CommandGen {
			return pbt.Custom("AddItems", func(t *pbt.T) pbt.Command {
				o := pbt.SampledFrom(m.orders).Draw(t, "order")
				ps := pbt.SliceOfN(pbt.SampledFrom(m.active()), 1, 5).Draw(t, "products")
				return pbt.Command{
					Name: "AddItems", Args: []any{o, ps},
					Pre: func() bool {
						return slices.Contains(m.orders, o) && !slices.ContainsFunc(ps, func(p pbt.Var) bool { return !slices.Contains(m.active(), p) })
					},
					Run: func(env pbt.Env) any {
						s, _ := c.do("POST", fmt.Sprintf("/orders/%d/items", id(env, o)), map[string]any{"items": items(env, ps)}, nil)
						return reply{Status: s}
					},
					Post: status(201),
				}
			})
		}
		importOrder := func() pbt.CommandGen {
			return pbt.Custom("Import", func(t *pbt.T) pbt.Command {
				cu := pbt.SampledFrom(m.customers).Draw(t, "customer")
				var ps []pbt.Var
				if active := m.active(); len(active) > 0 {
					ps = pbt.SliceOfN(pbt.SampledFrom(active), 0, 5).Draw(t, "products")
				}
				return pbt.Command{
					Name: "Import", Args: []any{cu, ps},
					Pre: func() bool {
						return slices.Contains(m.customers, cu) && !slices.ContainsFunc(ps, func(p pbt.Var) bool { return !slices.Contains(m.active(), p) })
					},
					Run: func(env pbt.Env) any {
						var r reply
						r.Status, _ = c.do("POST", "/admin/import", map[string]any{"customer_id": id(env, cu), "status": "paid", "items": items(env, ps)}, &r)
						return r
					},
					Post: status(201),
				}
			})
		}

		// snippet: commands
		// After every write, the property checks the budget of GET /orders.
		afterWrite := func(g pbt.CommandGen) pbt.CommandGen {
			return pbt.Map(g, func(cmd pbt.Command) pbt.Command {
				post := cmd.Post
				cmd.Post = func(env pbt.Env, got any) error {
					if err := post(env, got); err != nil {
						return err
					}
					orders, statements, err := c.listOrders()
					if err != nil {
						return err
					}
					return overBudget(orders, statements)
				}
				return cmd
			})
		}
		// commands offers only the writes that the model allows.
		commands := func() pbt.CommandGen {
			gens := []pbt.CommandGen{createCustomer, createProduct}
			if len(m.addressed) > 0 {
				gens = append(gens, deleteAddress())
			}
			if len(m.active()) > 0 {
				gens = append(gens, archiveProduct())
			}
			if len(m.customers) > 0 {
				gens = append(gens, createOrder(), importOrder())
			}
			if len(m.orders) > 0 && len(m.active()) > 0 {
				gens = append(gens, addItems())
			}
			return afterWrite(pbt.OneOf(gens...))
		}
		init := func() { m = model{} }
		pbt.Commands(init, commands, pbt.Length(1, 40)).Draw(t, "program").RunSequential(t)
		// snippet: end
		if targeted {
			t.Maximize("products in one response", float64(c.mostProducts))
		}
	}
}

// snippet: test
func TestOrdersQueryBudget(t *testing.T) {
	pbt.Check(t, ordersProperty(newClient(t), false), pbt.Checks(200))
}

// snippet: end

// TestOrdersQueryBudgetTargeted runs the same property as a targeted
// search toward responses with more distinct products, for 200 steps.
func TestOrdersQueryBudgetTargeted(t *testing.T) {
	pbt.Check(t, ordersProperty(newClient(t), true), pbt.SearchSteps(200))
}

// snippet: boundary
// TestOrderWith22Products is the boundary fixture from the spec: one order
// with 22 distinct products, the smallest list that needs a second batch
// and more than one key beyond the first 20.
func TestOrderWith22Products(t *testing.T) {
	c := newClient(t)
	if err := c.reset(); err != nil {
		t.Fatal(err)
	}
	var cu, o reply
	c.do("POST", "/customers", map[string]any{"name": "Ada", "address": nil}, &cu)
	c.do("POST", "/orders", map[string]int{"customer_id": cu.ID}, &o)
	for i := 0; i < 22; i += 5 {
		var in []shop.ItemInput
		for j := i; j < min(i+5, 22); j++ {
			var p reply
			c.do("POST", "/products", map[string]any{"name": "Tea", "price_cents": 450}, &p)
			in = append(in, shop.ItemInput{ProductID: p.ID, Quantity: 1})
		}
		if s, err := c.do("POST", fmt.Sprintf("/orders/%d/items", o.ID), map[string]any{"items": in}, nil); s != 201 {
			t.Fatalf("add items: status %d, %v", s, err)
		}
	}
	orders, statements, err := c.listOrders()
	if err != nil {
		t.Fatal(err)
	}
	if err := overBudget(orders, statements); err != nil {
		t.Fatal(err)
	}
}

// snippet: end
