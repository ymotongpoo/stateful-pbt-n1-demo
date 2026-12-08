# shop: HTTP API and performance contract (version 3)

This is the specification given to anyone who writes tests for the demo service, including AI models. It describes behaviour only. It does not describe the implementation.

## Architecture

`shop` is a Go HTTP service backed by PostgreSQL. Tests run the service in the same process (`net/http/httptest`) against a fresh database. The test helper counts every SQL statement that the service sends while it handles one HTTP request, and classifies each statement by its table (see "Statement classes").

## Data

- A customer has a name and an optional address (a string, or none).
- A product has a name and a price in cents. Deleting a product archives it: existing order items keep it and show it as archived; new items cannot use it.
- An order belongs to one customer, has a status (`open`, `paid`, `shipped`), and has zero or more items. An item refers to one product and has a quantity from 1 to 99.
- Orders imported from the old system (`POST /admin/import`) have no stored total. The service computes their total from their items when it shows them. Orders created through the normal API have a stored total, which the service updates when items change.
- Every write gets the next value of a logical clock. "Newest first" means the order with the larger creation clock comes first.

## Endpoints

| Method and path | Body | Result |
|---|---|---|
| `POST /customers` | `{"name": string, "address": string or null}` | `201`, `{"id": int}` |
| `PUT /customers/{id}/address` | `{"line": string}` | `204` |
| `DELETE /customers/{id}/address` | none | `204` |
| `POST /products` | `{"name": string, "price_cents": int}` | `201`, `{"id": int}` |
| `DELETE /products/{id}` | none | `204`; archives the product |
| `POST /orders` | `{"customer_id": int}` | `201`, `{"id": int}`; status `open`, no items |
| `POST /orders/{id}/items` | `{"items": [{"product_id": int, "quantity": int}]}` with 1 to 5 entries | `201`, `{"item_ids": [int]}` in the order of the request; `409` if a product is archived |
| `DELETE /orders/{id}/items/{item_id}` | none | `204` |
| `POST /orders/{id}/status` | `{"status": "open" \| "paid" \| "shipped"}` | `204` |
| `POST /admin/import` | `{"customer_id": int, "status": string, "items": [{"product_id": int, "quantity": int}]}` with 0 to 5 entries | `201`, `{"id": int, "item_ids": [int]}` (item ids in the order of the request); an imported order with no stored total; `409` if a product is archived |
| `GET /orders?status=&limit=` | none | `200`, a list of orders, newest first |
| `GET /customers/{id}/orders` | none | `200`, the customer's orders, newest first; `404` if the customer does not exist |

`status` is optional and filters by status. `limit` is 1 to 200 and defaults to 50. Invalid bodies return `400`.

- Ids are positive integers. An id that does not exist returns `404`, including `0` and negative numbers. A path that the service does not know returns `404`.
- Strings (names and address lines) must not contain the NUL character (U+0000). A body with one returns `400` before the service sends any statement.

Edge cases of the write endpoints:

- Imported orders are read-only: `POST /orders/{id}/items`, `DELETE /orders/{id}/items/{item_id}` and `POST /orders/{id}/status` on an imported order return `409`.
- `DELETE /customers/{id}/address` on a customer without an address returns `204` and changes nothing.
- `DELETE /products/{id}` on an archived product returns `204` and changes nothing.
- Adding the same product twice creates two separate items.
- `DELETE /orders/{id}/items/{item_id}` returns `404` if the item does not belong to that order.
- Setting an address replaces the current one. A customer has at most one current address.

Each order in a list has:

- `id`, `status`, `imported` (true for imported orders), `total_cents`
- `customer`: `{id, name, address}`, where `address` is a string or `null`
- `items`: a list of `{id, quantity, product: {id, name, price_cents, archived}}`, in the order the items were added

`total_cents` is the sum of `quantity * price_cents` over the items, using each product's price at the time of the response.

## Statement classes

The helper classifies every statement by the first table after `FROM` (for `SELECT`) or the target table (for other statements). The tables are `orders`, `customers`, `addresses`, `order_items` and `products`. A statement that the helper cannot classify is reported as `unknown`.

## Performance contract

For `GET /orders` and `GET /customers/{id}/orders` with status `200`, the statements of one request must stay within this budget. Let the response contain O orders, C distinct customers and P distinct products (counted over all items). The budget is an upper limit: a test must not require the service to use exactly this many statements.

| Table | `GET /orders` | `GET /customers/{id}/orders` |
|---|---|---|
| `customers` | at most `ceil(C / 20)` | exactly 1 (the existence check), and no more |
| `orders` | exactly 1 | exactly 1 |
| `addresses` | at most `ceil(C / 20)` | at most `ceil(C / 20)` |
| `order_items` | at most `ceil(O / 20)` | at most `ceil(O / 20)` |
| `products` | at most `ceil(P / 20)` | at most `ceil(P / 20)` |
| any other, or `unknown` | 0 | 0 |

- "Distinct customers" includes customers with and without an address.
- The rows marked "exactly 1" are fixed costs and apply to every `200` response, including an empty list. For `GET /customers/{id}/orders`, the existence check also loads the customer shown in each order, so C adds no further `customers` statement.
- Every other row is a variable cost. A table whose key count is 0 must not be queried (for example, no `order_items` statement when the response has no orders, and no `addresses` statement for a customer with no orders).
- `GET /customers/{id}/orders` with status `404` may send at most 1 statement on `customers` and none on other tables. A request with status `400` sends no statements.
- The items of all orders, and the totals of imported orders, come from the same `order_items` statements. An imported order must not cost an extra statement.
- The service sends no statements for a request after it has written the response.

## Where the demo counts statements

The tests in this repository run the service in the test process. `shop/counter.go` wraps the `database/sql` driver and records the table of each statement, over one connection and one request at a time. `budget_test.go` compares those counts with the table above.
