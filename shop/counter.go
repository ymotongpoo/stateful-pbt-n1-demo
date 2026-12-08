// SPDX-FileCopyrightText: 2026 Yoshi Yamaguchi
// SPDX-License-Identifier: Apache-2.0

package shop

import (
	"context"
	"database/sql/driver"
	"errors"
	"regexp"
	"strings"
)

type Statements struct {
	Total   int            `json:"total"`
	ByTable map[string]int `json:"by_table"`
	SQL     []string       `json:"sql"`
	Marker  string         `json:"marker"`
}

var tablePattern = regexp.MustCompile(`(?i)^\s*(?:SELECT\b[\s\S]*?\bFROM|INSERT\s+INTO|UPDATE|DELETE\s+FROM|TRUNCATE(?:\s+TABLE)?)\s+"?([a-z_]+)"?\b`)

func Classify(q string) string {
	m := tablePattern.FindStringSubmatch(q)
	if len(m) < 2 {
		return "unknown"
	}
	s := strings.ToLower(m[1])
	switch s {
	case "orders", "customers", "addresses", "order_items", "products":
		return s
	}
	return "unknown"
}

type connector struct {
	inner   driver.Connector
	current *Statements
}

func (c *connector) Driver() driver.Driver { return c.inner.Driver() }
func (c *connector) Connect(ctx context.Context) (driver.Conn, error) {
	x, e := c.inner.Connect(ctx)
	if e != nil {
		return nil, e
	}
	return &countConn{x, c}, nil
}

type countConn struct {
	driver.Conn
	owner *connector
}

func (c *countConn) record(q string) {
	s := c.owner.current
	if s == nil {
		return
	}
	s.Total++
	s.SQL = append(s.SQL, q)
	s.ByTable[Classify(q)]++
}
func (c *countConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("prepared statements disabled")
}
func (c *countConn) ExecContext(ctx context.Context, q string, a []driver.NamedValue) (driver.Result, error) {
	c.record(q)
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, q, a)
}
func (c *countConn) QueryContext(ctx context.Context, q string, a []driver.NamedValue) (driver.Rows, error) {
	c.record(q)
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, q, a)
}
func (c *countConn) Exec(q string, a []driver.Value) (driver.Result, error) {
	n := make([]driver.NamedValue, len(a))
	for i, v := range a {
		n[i] = driver.NamedValue{Ordinal: i + 1, Value: v}
	}
	return c.ExecContext(context.Background(), q, n)
}
func (c *countConn) Query(q string, a []driver.Value) (driver.Rows, error) {
	n := make([]driver.NamedValue, len(a))
	for i, v := range a {
		n[i] = driver.NamedValue{Ordinal: i + 1, Value: v}
	}
	return c.QueryContext(context.Background(), q, n)
}

// marker deliberately uses the underlying connection, never the counting methods.
func (c *countConn) marker(ctx context.Context, q string) error {
	_, e := c.Conn.(driver.ExecerContext).ExecContext(ctx, q, nil)
	return e
}

func (c *countConn) PrepareContext(context.Context, string) (driver.Stmt, error) {
	return nil, errors.New("prepared statements disabled")
}

func (c *countConn) ResetSession(ctx context.Context) error {
	if r, ok := c.Conn.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return nil
}
