#!/bin/sh
# Prints the license texts of everything that ends up inside the binary.
set -eu
cd "$(dirname "$0")/.."

show() { # name, files
  name=$1; shift
  printf '\n================================================================\n%s\n================================================================\n\n' "$name"
  cat "$@"
}

echo "Trunkline contains the following software. Each part keeps its own license."
show "Go $(go env GOVERSION), standard library and runtime" "$(go env GOROOT)/LICENSE"
CGO_ENABLED=0 GOOS=linux go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}}|{{.Dir}}{{end}}{{end}}' . | sort -u |
  while IFS='|' read -r name dir; do
    # shellcheck disable=SC2046 # module paths contain no spaces
    set -- $(find "$dir" -maxdepth 1 -type f \( -iname 'LICENSE*' -o -iname 'COPYING*' -o -iname 'NOTICE*' \) | sort)
    [ $# -gt 0 ] || { echo "no license file for $name" >&2; exit 1; }
    show "$name" "$@"
  done
for p in react react-dom scheduler @fontsource-variable/geist @fontsource-variable/geist-mono; do
  d=web/node_modules/$p
  show "$p $(sed -n 's/^ *"version": "\(.*\)".*/\1/p' "$d/package.json" | head -1)" "$d/LICENSE"
done
