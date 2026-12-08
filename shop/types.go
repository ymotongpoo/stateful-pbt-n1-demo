// SPDX-FileCopyrightText: 2026 Yoshi Yamaguchi
// SPDX-License-Identifier: Apache-2.0

package shop

import (
	"bytes"
	"encoding/json"
	"fmt"
)

type Customer struct {
	ID      int     `json:"id"`
	Name    string  `json:"name"`
	Address *string `json:"address"`
}
type Product struct {
	ID         int    `json:"id"`
	Name       string `json:"name"`
	PriceCents int    `json:"price_cents"`
	Archived   bool   `json:"archived"`
}
type Item struct {
	ID       int     `json:"id"`
	Quantity int     `json:"quantity"`
	Product  Product `json:"product"`
}
type Order struct {
	ID         int      `json:"id"`
	Status     string   `json:"status"`
	Imported   bool     `json:"imported"`
	TotalCents int      `json:"total_cents"`
	Customer   Customer `json:"customer"`
	Items      []Item   `json:"items"`
}
type ItemInput struct {
	ProductID int `json:"product_id"`
	Quantity  int `json:"quantity"`
}
type Clock interface {
	Next() int64
	Reset()
}
type LogicalClock struct{ Value int64 }

func (c *LogicalClock) Next() int64 { c.Value++; return c.Value }
func (c *LogicalClock) Reset()      { c.Value = 0 }

// Required ids distinguish absent/null fields from explicit unknown ids such as zero.
func (x *ItemInput) UnmarshalJSON(data []byte) error {
	var v struct {
		ProductID *int `json:"product_id"`
		Quantity  *int `json:"quantity"`
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if e := d.Decode(&v); e != nil {
		return e
	}
	if v.ProductID == nil || v.Quantity == nil {
		return fmt.Errorf("missing item fields")
	}
	x.ProductID = *v.ProductID
	x.Quantity = *v.Quantity
	return nil
}
