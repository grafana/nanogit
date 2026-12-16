# Agent loop benchmark report

nanogit against the git CLI on the steps of a coding agent's loop. See the [Agent Loop Benchmark](README.md#agent-loop-benchmark) section for the scenarios and how to run them.

These are first runs to check the harness, not a final result: 3 runs per row, one latency point, a macOS client, and no bandwidth limit. `small`, `large` and `xlarge` are synthetic repositories; `code` is a snapshot of a real one. The first run was taken before the harness was committed, hence `-dirty`; the code is the same.

## small and code

- Date: 2026-12-15T13:12:42+01:00
- nanogit: v1.7.10-2-ga9be528-dirty
- Client: git version 2.50.1 (Apple Git-155) on darwin/arm64
- Server: gitea/gitea:1.26, git version 2.52.0
- Network: 50ms added round trip, bandwidth unlimited
- Runs per row: 3, each from a new process and an empty directory

Values are medians over successful runs. Peak RSS is the largest single process, so it understates git, which forks helpers.

| Scenario | Repo | Files | Client | OK | Wall p50 | Wall p90 | Requests | 401s | Conns | Sent | Received | Peak RSS | Fidelity |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| FullClone | small | 132 | nanogit-defaults | 3/3 | 10.92s | 11.03s | 135 | 0 | 1 | 54.5 KB | 442.5 KB | 18.5 MB | pass |
| FullClone | small | 132 | nanogit-50x10 | 3/3 | 633.4ms | 635.4ms | 6 | 0 | 3 | 8.9 KB | 396.2 KB | 18.0 MB | pass |
| FullClone | small | 132 | git-shallow | 3/3 | 545.5ms | 552.8ms | 3 | 0 | 1 | 1.2 KB | 386.6 KB | 6.2 MB | – |
| ScopedClone1pct | small | 1 | nanogit-50x10 | 3/3 | 404.6ms | 409.7ms | 4 | 0 | 1 | 1.8 KB | 25.2 KB | 13.8 MB | pass |
| ScopedClone1pct | small | 1 | git-sparse | 3/3 | 580.4ms | 582.2ms | 5 | 0 | 2 | 1.9 KB | 17.1 KB | 5.8 MB | pass |
| ScopedClone10pct | small | 13 | nanogit-50x10 | 3/3 | 469.8ms | 474.1ms | 4 | 0 | 1 | 2.4 KB | 67.5 KB | 14.0 MB | pass |
| ScopedClone10pct | small | 13 | git-sparse | 3/3 | 678.7ms | 679.7ms | 5 | 0 | 2 | 2.5 KB | 59.5 KB | 5.8 MB | pass |
| EditNoCheckout1 | small | 1 | nanogit | 3/3 | 623.7ms | 673.1ms | 7 | 0 | 1 | 4.2 KB | 20.3 KB | 15.7 MB | – |
| EditNoCheckout1 | small | 1 | git-sparse | 3/3 | 977.4ms | 981.7ms | 8 | 1 | 3 | 3.3 KB | 13.3 KB | 5.9 MB | – |
| EditNoCheckout1 | small | 1 | git-persistent | 3/3 | 378.5ms | 396.6ms | 3 | 1 | 1 | 1.4 KB | 2.0 KB | 5.9 MB | – |
| EditNoCheckout10 | small | 10 | nanogit | 3/3 | 1.39s | 1.44s | 16 | 0 | 2 | 59.6 KB | 64.6 KB | 16.3 MB | – |
| EditNoCheckout10 | small | 10 | git-sparse | 3/3 | 1.05s | 1.07s | 8 | 1 | 3 | 5.8 KB | 56.1 KB | 6.0 MB | – |
| EditNoCheckout10 | small | 10 | git-persistent | 3/3 | 429.3ms | 437.6ms | 3 | 1 | 1 | 3.4 KB | 2.8 KB | 6.1 MB | – |
| FullClone | code | 19582 | nanogit-50x10 | 3/3 | 5.50s | 5.74s | 395 | 0 | 76 | 1.1 MB | 46.8 MB | 67.9 MB | fail: 691 mode |
| FullClone | code | 19582 | git-shallow | 3/3 | 3.81s | 3.82s | 3 | 0 | 1 | 1.2 KB | 45.6 MB | 100.0 MB | – |
| ScopedClone1pct | code | 195 | nanogit-50x10 | 3/3 | 952.8ms | 978.8ms | 7 | 0 | 5 | 12.4 KB | 869.7 KB | 35.3 MB | pass |
| ScopedClone1pct | code | 195 | git-sparse | 3/3 | 1.24s | 1.25s | 7 | 0 | 3 | 7.3 KB | 856.5 KB | 12.6 MB | pass |
| ScopedClone10pct | code | 1958 | nanogit-50x10 | 3/3 | 1.44s | 1.51s | 43 | 0 | 20 | 111.1 KB | 4.0 MB | 44.9 MB | pass |
| ScopedClone10pct | code | 1958 | git-sparse | 3/3 | 1.90s | 2.17s | 7 | 0 | 3 | 47.8 KB | 3.9 MB | 17.9 MB | pass |
| EditNoCheckout1 | code | 1 | nanogit | 3/3 | 1.06s | 1.08s | 7 | 0 | 1 | 6.8 KB | 1.6 MB | 39.3 MB | – |
| EditNoCheckout1 | code | 1 | git-sparse | 3/3 | 1.52s | 1.54s | 10 | 1 | 4 | 4.0 KB | 805.8 KB | 11.5 MB | – |
| EditNoCheckout1 | code | 1 | git-persistent | 3/3 | 971.4ms | 1.09s | 3 | 1 | 1 | 1.4 KB | 2.0 KB | 34.1 MB | – |
| EditNoCheckout10 | code | 10 | nanogit | 3/3 | 1.85s | 1.86s | 16 | 0 | 1 | 65.3 KB | 1.6 MB | 42.1 MB | – |
| EditNoCheckout10 | code | 10 | git-sparse | 3/3 | 1.87s | 1.94s | 12 | 1 | 5 | 8.0 KB | 835.6 KB | 11.5 MB | – |
| EditNoCheckout10 | code | 10 | git-persistent | 3/3 | 844.1ms | 1.12s | 3 | 1 | 1 | 4.2 KB | 2.8 KB | 28.4 MB | – |

## large and xlarge

- Date: 2026-12-16T09:29:51+01:00
- nanogit: v1.7.10-3-gf84b464
- Client: git version 2.50.1 (Apple Git-155) on darwin/arm64
- Server: gitea/gitea:1.26, git version 2.52.0
- Network: 50ms added round trip, bandwidth unlimited
- Runs per row: 3, each from a new process and an empty directory

Values are medians over successful runs. Peak RSS is the largest single process, so it understates git, which forks helpers.

| Scenario | Repo | Files | Client | OK | Wall p50 | Wall p90 | Requests | 401s | Conns | Sent | Received | Peak RSS | Fidelity |
|---|---|---|---|---|---|---|---|---|---|---|---|---|---|
| FullClone | large | 4412 | nanogit-50x10 | 3/3 | 2.44s | 2.48s | 92 | 0 | 32 | 248.4 KB | 29.5 MB | 44.1 MB | pass |
| FullClone | large | 4412 | git-shallow | 3/3 | 1.96s | 1.97s | 3 | 0 | 1 | 1.2 KB | 29.4 MB | 36.5 MB | – |
| ScopedClone1pct | large | 38 | nanogit-50x10 | 3/3 | 769.2ms | 776.4ms | 4 | 0 | 2 | 3.6 KB | 409.8 KB | 19.6 MB | pass |
| ScopedClone1pct | large | 38 | git-sparse | 3/3 | 923.9ms | 940.0ms | 5 | 0 | 2 | 2.8 KB | 368.7 KB | 7.3 MB | pass |
| ScopedClone10pct | large | 441 | nanogit-50x10 | 3/3 | 1.16s | 1.25s | 12 | 0 | 10 | 26.2 KB | 3.0 MB | 33.6 MB | pass |
| ScopedClone10pct | large | 441 | git-sparse | 3/3 | 1.45s | 2.30s | 5 | 0 | 2 | 12.5 KB | 3.0 MB | 10.0 MB | pass |
| EditNoCheckout1 | large | 1 | nanogit | 3/3 | 835.4ms | 845.4ms | 7 | 0 | 1 | 4.9 KB | 294.4 KB | 20.6 MB | – |
| EditNoCheckout1 | large | 1 | git-sparse | 3/3 | 1.14s | 1.15s | 8 | 1 | 3 | 3.3 KB | 150.3 KB | 6.7 MB | – |
| EditNoCheckout1 | large | 1 | git-persistent | 3/3 | 650.4ms | 957.7ms | 3 | 1 | 1 | 1.4 KB | 2.0 KB | 7.6 MB | – |
| EditNoCheckout10 | large | 10 | nanogit | 3/3 | 1.65s | 1.66s | 16 | 0 | 1 | 86.1 KB | 333.4 KB | 20.5 MB | – |
| EditNoCheckout10 | large | 10 | git-sparse | 3/3 | 1.20s | 1.21s | 8 | 1 | 3 | 6.0 KB | 187.8 KB | 6.9 MB | – |
| EditNoCheckout10 | large | 10 | git-persistent | 3/3 | 759.5ms | 865.0ms | 3 | 1 | 1 | 3.7 KB | 2.8 KB | 8.0 MB | – |
| FullClone | xlarge | 20418 | nanogit-50x10 | 3/3 | 6.59s | 6.59s | 412 | 0 | 63 | 1.1 MB | 245.4 MB | 76.9 MB | pass |
| FullClone | xlarge | 20418 | git-shallow | 3/3 | 10.20s | 10.39s | 3 | 0 | 1 | 1.2 KB | 245.2 MB | 255.3 MB | – |
| ScopedClone1pct | xlarge | 199 | nanogit-50x10 | 3/3 | 1.28s | 1.35s | 7 | 0 | 5 | 12.6 KB | 3.2 MB | 40.0 MB | pass |
| ScopedClone1pct | xlarge | 199 | git-sparse | 3/3 | 1.28s | 1.38s | 5 | 0 | 2 | 6.7 KB | 3.2 MB | 14.2 MB | pass |
| ScopedClone10pct | xlarge | 2036 | nanogit-50x10 | 3/3 | 1.89s | 1.95s | 44 | 0 | 16 | 115.4 KB | 25.2 MB | 78.8 MB | pass |
| ScopedClone10pct | xlarge | 2036 | git-sparse | 3/3 | 2.25s | 2.26s | 5 | 0 | 2 | 50.8 KB | 25.1 MB | 36.1 MB | pass |
| EditNoCheckout1 | xlarge | 1 | nanogit | 3/3 | 1.04s | 1.19s | 7 | 0 | 1 | 7.3 KB | 1.1 MB | 33.8 MB | – |
| EditNoCheckout1 | xlarge | 1 | git-sparse | 3/3 | 1.31s | 1.33s | 8 | 1 | 3 | 3.3 KB | 589.7 KB | 10.5 MB | – |
| EditNoCheckout1 | xlarge | 1 | git-persistent | 3/3 | 1.23s | 1.28s | 3 | 1 | 1 | 1.4 KB | 2.0 KB | 12.6 MB | – |
| EditNoCheckout10 | xlarge | 10 | nanogit | 3/3 | 1.95s | 1.99s | 16 | 0 | 2 | 276.9 KB | 1.2 MB | 34.2 MB | – |
| EditNoCheckout10 | xlarge | 10 | git-sparse | 3/3 | 1.50s | 1.53s | 8 | 1 | 3 | 10.5 KB | 694.0 KB | 10.6 MB | – |
| EditNoCheckout10 | xlarge | 10 | git-persistent | 3/3 | 744.8ms | 1.20s | 3 | 1 | 1 | 8.2 KB | 2.8 KB | 11.4 MB | – |
