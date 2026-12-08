# stateful-pbt-n1-demo

The demo for the FOSDEM 2027 talk "AI Helps Write the Property, the CPU Finds the N+1 Query"
(Testing and Continuous Delivery devroom).

A small Go shop service stores its data in PostgreSQL. Its spec, [API.md](API.md), gives
`GET /orders` a budget of SQL statements for each table. Four planted bugs each add one
statement per row, and each bug shows up only for one state of the data. The test in
[budget_test.go](budget_test.go) is a stateful property-based test written with
[pbt](https://github.com/ymotongpoo/pbt). It generates sequences of writes, checks the
budget after every write, and shrinks a failure to a short sequence that fails the same way.

## The planted bugs

Select a version of the service with a build tag. Without a tag, you get the correct service.

| Tag | State in the listed orders | Extra statements | Fewest writes |
| --- | --- | --- | --- |
| `d1` | An item's product is archived | 1 on `products` per such item | 4 |
| `d2` | A customer's address is deleted | 1 on `addresses` per such customer | 3 |
| `d3` | An order is imported | 1 on `order_items` per imported order | 2 |
| `d4` | Over 20 distinct products | 1 on `products` per product after the 20th | 28 |

The response body stays correct in every version. Only the number of statements changes.

## The tests

- `TestOrdersQueryBudget`: after every write, `GET /orders` must stay within the budget.
- `TestOrdersQueryBudgetTargeted`: the same property as a targeted search toward more
  distinct products in one response.
- `TestOrderWith22Products`: a fixed test at the boundary of the budget. It finds `d4`,
  which the generated writes do not reach.

## Run

You need Go (the version in [go.mod](go.mod) or later) and Docker.

```sh
./db.sh up                      # starts PostgreSQL 18.1 in Docker and prints the DSN
export SHOP_DSN=$(./db.sh dsn)
go test -v -run '^TestOrdersQueryBudget$' -pbt.seed=2000 .        # correct service: passes
go test -tags d1 -run '^TestOrdersQueryBudget$' -pbt.seed=2000 .   # d1: fails
go test -tags d4 -run '^TestOrderWith22Products$' .               # d4: the fixed test fails
./db.sh down
```

## The saved case and CI

When a run fails, pbt saves the shrunk case under `testdata/pbt/`, and every later
`go test` replays the saved cases before it generates new sequences. This repository commits
the case that `d1` saved. The workflow in [.github/workflows/test.yml](.github/workflows/test.yml)
runs the tests against PostgreSQL on every push and pull request, so a change that brings
the `d1` query back fails on the saved case. When the tests fail, the workflow adds an
annotation for each saved case that still fails, which you can read on the pull request's
Checks tab without signing in. Signed-in viewers also find the pbt report in the job summary.

The `d1` run above replays the saved case first and fails on it at once. To watch pbt find
and shrink `d1` from the start, move `testdata/pbt` out of the way before you run it.

## License

Apache License 2.0. See [LICENSE](LICENSE).
