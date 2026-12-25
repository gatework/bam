# Offline SDK benchmarks

The [benchmarks](../resource_bench_test.go) exercise the public client using an
in-memory HTTP transport. They measure request construction, JSON and traversal.
No appliance or network latency is included.

The comparison used the pre-review working tree based on v0.4.2, including its
existing client guard and transport edits, and the revised implementation. Both
binaries ran on Darwin arm64 with Go 1.27.5. Ten alternating samples per revision
used one Go scheduler thread, a 200 ms target per benchmark and benchstat.
The timings below are medians and depend on host load.

| Operation | Before | After | Allocations before / after |
| --- | ---: | ---: | ---: |
| Read one typed IP address | 10.82 µs | 5.27 µs | 107 / 49 |
| Read, edit and replace a document | 16.49 µs | 11.98 µs | 185 / 133 |
| Read 10,000 host links over ten pages | 4.74 ms | 4.89 ms | about 20,990 / 20,950 |
| Resolve an ordinary zone through twelve levels | 83.05 µs | 79.48 µs | 1,007 / 885 |

The first two time reductions were statistically significant in this run.
The page and zone timings showed no significant difference. Preserve the
validation, iteration limits and readback contracts when tuning these paths.

```sh
GOWORK=off GOMAXPROCS=1 go test . -run '^$' -bench . -benchmem -benchtime=200ms -count=10
```
