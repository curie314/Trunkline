# Contributing

Bug reports and suggestions are welcome as issues. For a larger change, please open an issue first, so we
can agree on the approach before you spend time on it.

## Working on it

Needs Go 1.27+ and Node 22+.

    ./build.sh                                   # everything: interface, tests, binaries, archive
    go test ./...                                # tests only (build the interface once first)
    go run . server -demo -db /tmp/demo/demo.db  # sample traffic on http://localhost:8080
    cd web && npm run dev                        # interface with live reload, next to the line above

- Add a test when you fix a bug or change how something is counted.
- Every figure must be explainable. If something is an estimate, the interface says so.
- Never put real phone numbers, addresses, captures or keys in code, tests or screenshots. Use numbers that
  are clearly made up and addresses from 192.0.2.0/24, 198.51.100.0/24 or 203.0.113.0/24.

## License of contributions

Trunkline is under the GNU Affero General Public License, version 3. By contributing, you agree that your
contribution is released under the same license.
