# Performance testing protocol

How to measure Klustr's behavior on large, busy clusters before and after a
change, so performance work stays data-driven.

## 1. Microbenchmarks (no cluster)

Initial loads and resyncs walk the informer cache, project rows, sort them and
serialize the list for Wails. Incremental updates send only changed rows and
removed keys. Workloads Overview counts health directly from the caches.
The Go benchmarks use 500, 1,500 and 5,000 pods for the full-list and overview
measurements.

```bash
go test ./internal/kube -run='^$' -bench='BenchmarkPods|BenchmarkPodInfo|BenchmarkMarshal|BenchmarkWorkloadsOverview' -benchmem -count=10 > before.txt
# make the change, then:
go test ./internal/kube -run='^$' -bench='BenchmarkPods|BenchmarkPodInfo|BenchmarkMarshal|BenchmarkWorkloadsOverview' -benchmem -count=10 > after.txt
go run golang.org/x/perf/cmd/benchstat@latest before.txt after.txt
```

What each one isolates:

| Benchmark | Measures |
|---|---|
| `BenchmarkPods` | end-to-end Go cost: lister walk + projection + sort |
| `BenchmarkPodInfosFrom` | projection + sort only (no lister) |
| `BenchmarkPodInfoFrom` | per-object projection cost |
| `BenchmarkMarshalPodInfos` | JSON serialization of the full pod list for Wails |
| `BenchmarkMarshalPodDelta` | JSON serialization of 25 upserts and 3 removals |
| `BenchmarkWorkloadsOverview` | Health counts across all eight kinds with only the pod cache populated |

Run the frontend benchmarks with the same Node version. `applyDelta` isolates
the merge. `resourceRows` compares TanStack's default row models against
ResourceTable for 25 updates in 5,000 rows, sorted by name with 100 rows per
page. Both exclude bridge latency and rendering.

```bash
cd frontend && npm exec -- vitest bench --run --reporter=verbose src/lib/applyDelta.bench.ts src/features/_shared/resourceRows.bench.ts
```

## 2. Opt-in runtime profiling

Both knobs are off by default and cost nothing in production builds.

- `KLUSTR_PPROF=127.0.0.1:6060` (or `:6060`) starts a **loopback-only** pprof
  server (`net/http/pprof`).
- `KLUSTR_PERF_TRACE=1` logs `[perf]` lines: Go-side `build=` per list call, and
  (in DEV builds) a frontend `roundtrip=`/`apply=` line per refetch.

```bash
KLUSTR_PPROF=127.0.0.1:6060 KLUSTR_PERF_TRACE=1 wails3 dev
# while a list view is open and synced:
go tool pprof -http=: http://127.0.0.1:6060/debug/pprof/heap        # cache RAM (inuse_space)
go tool pprof -http=: http://127.0.0.1:6060/debug/pprof/allocs      # allocation churn
go tool pprof -seconds=30 http://127.0.0.1:6060/debug/pprof/profile # CPU during churn
```

The heap profile's `inuse_space` (focus on `ManagedFieldsEntry` / `FieldsV1`) is
how the managedFields-stripping memory win is proven before/after.

## 3. End-to-end against a large simulated cluster

A kwok-based simulation that spins up ~1500 pods/cluster across two clusters plus
a sustained watch-event storm lives in the developer's local fixtures under
`hack/sim/` (`sim-up.sh`, `sim-churn.sh`, `sim-down.sh`) — that directory is
local-only and not part of the repo. Any equivalent large cluster works.

Protocol (run before and after the change under identical sim state):

1. Bring up the simulation (`hack/sim/sim-up.sh`, ~1500 pods/cluster).
2. Launch with profiling: `KLUSTR_PPROF=127.0.0.1:6060 KLUSTR_PERF_TRACE=1 wails3 dev`.
3. Attach to a sim context, open the Pods view, wait for sync.
4. Baseline capture:
   - heap `inuse_space` of the pod informer cache (pprof),
   - a few `[perf] … roundtrip=/apply=` console lines + `[perf] list … build=` Go logs.
5. Start churn (`hack/sim/sim-churn.sh`, ~25 events/sec); capture a 30s CPU profile.
6. Apply the change, rebuild, repeat steps 4–5 identically.
7. Tear down (`hack/sim/sim-down.sh`).

Report: heap `inuse_space` before/after, CPU `top10` before/after, and the median
`roundtrip`/`apply` numbers.

## Reading the numbers

- `roundtrip` ≈ bridge + Go build + JSON parse. Cross-reference against the Go
  `build=` log to isolate the pure bridge + parse slice.
- `apply` ≈ `stableList` diff + React state set — the JS cost a delta protocol
  also reduces (deltas bypass `stableList`).
