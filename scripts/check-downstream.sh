#!/bin/sh
# Verify the co-developed suite against this checkout without rewriting module pins.
set -eu
root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd -P)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export GOWORK=off
go_cmd=${GO:-go}
for project in bam-cli netops-cli net-mcp; do
    (
        cd "$root/../$project"
        cp go.mod "$tmp/$project.mod"
        cp go.sum "$tmp/$project.sum"
        modfile="$tmp/$project.mod"
        modules="bam netops net-connector expect"
        if [ "$project" != bam-cli ]; then
            modules="$modules bam-cli baseline fabric firemon swtele wireless"
        fi
        if [ "$project" = net-mcp ]; then
            modules="$modules netops-cli"
        fi
        for module in $modules; do
            source_dir=$(cd "$root/../$module" && pwd -P)
            "$go_cmd" mod edit "-modfile=$modfile" "-replace=github.com/gatework/$module=$source_dir"
        done
        "$go_cmd" mod tidy "-modfile=$modfile"
        export GOFLAGS="-mod=readonly -modfile=$modfile"
        "$go_cmd" list -m github.com/gatework/bam
        make GOWORK=off "GO=$go_cmd" "GOFLAGS=$GOFLAGS" check
        if [ "$project" = net-mcp ]; then
            python3 scripts/verify-routes.py --domains bam
            python3 scripts/verify-managed-bam.py
        fi
    )
done
