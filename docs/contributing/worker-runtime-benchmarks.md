# Worker runtime measurements

These results cover local Go operations. They do not measure model response time, network traffic, end-to-end round duration or model quality across tasks.

## Pane classification

A Codex agent and Claude Code (Opus 5.5) each received the same brief and source snapshot at `029ddb30b`. Both could read files and edit the same three paths. Neither ran tests or saw the benchmark before submitting. There was one submission per agent. The comparison measures the submitted Go code. Repeating the benchmark measures timing variability within those submissions.

The brief asked for faster worker polling with lower allocation while preserving exact state and evidence. It included mixed line separators, invalid UTF-8, extreme window sizes, echoed relay text, quota messages and retry precedence. The baseline, both candidates and the integrated code produced identical state and evidence hashes across 20,000 deterministic mixed-input cases and 12,000 additional relay cases. Agreement preserves existing behavior, including any mistakes shared with the baseline.

Median microseconds per classification, lower is faster. Each row has equal weight in the geometric mean of time ratios.

| Synthetic capture | Original | Claude submission | Codex submission | Integrated |
| --- | ---: | ---: | ---: | ---: |
| Short Claude idle | 168.1 | 165.3 | 39.5 | 38.8 |
| Short Claude done | 80.6 | 8.1 | 2.8 | 2.8 |
| Full Claude busy | 1,445.8 | 1,289.0 | 239.7 | 235.4 |
| Full Codex done | 753.1 | 55.6 | 15.0 | 15.6 |
| Codex busy, last 40 lines | 1,383.0 | 653.6 | 70.6 | 69.6 |
| Claude done, last 40 lines | 1,090.8 | 36.6 | 7.8 | 7.9 |
| Claude idle, last 40 lines | 1,558.9 | 859.4 | 232.1 | 225.4 |
| Claude quota prompt | 275.7 | 236.0 | 245.3 | 226.6 |

The Codex submission was faster in seven cases, with a geometric mean speedup of 3.73× over Claude's submission. Claude's code was faster on the quota prompt. The integrated version adds lazy initialization and shares relay detection with the watcher. Its geometric mean speedup over the original was 13.07×. These are warm calls. They exclude one-time pattern compilation and process startup.

The first run gave the Codex busy case an idle input. The table uses a fresh replay with the actual background-terminal wait message. Every fixture verifies its state before timing. No candidate changed for the replay.

The host ran Go 1.22.12 on Linux amd64 (AMD EPYC Rome). Each binary ran on the same logical CPU with `GOMAXPROCS=1`. Six runs at 250 ms per benchmark used all six orders of the baseline and the two candidates, followed by the integrated code in each round. Other tests ran on the same machine, so small differences can be noise. The synthetic long captures have 1,800 repeated output lines before the final message. Typical hosts may already limit scrollback.

## Transcript accounting

The same synthetic Claude fixtures ran five times per reader, alternating the order, on one logical CPU. Each benchmark measured reading existing local files and computing usage. Times and allocated bytes per operation are medians. Allocated bytes include transient memory.

| Synthetic session | Original time | New time | Original bytes | New bytes |
| --- | ---: | ---: | ---: | ---: |
| One small row | 101.6 µs | 10.6 µs | 1,049,472 | 8,976 |
| Main session and 16 small subagent files | 2.226 ms | 0.393 ms | 17,895,520 | 176,744 |
| 1,500 rows with 1 KiB payloads | 11.49 ms | 11.48 ms | 3,533,285 | 764,853 |
| Two rows with 2 MiB payloads | 20.08 ms | 20.67 ms | 9,454,974 | 8,389,866 |

The 8 KiB reader reuses overflow storage and supports unterminated final rows. The largest fixture was about 3% slower in this run and 4% faster in a second clean replay. Large-row throughput was roughly flat. The repeat measured 5.33× faster accounting for 16 subagents and the same 99% drop in allocated bytes.

## Repeating the integrated measurements

Run from the repository root. The worker tests build an isolated CLI before the benchmarks begin.

```sh
go test ./internal/worker -run '^$' -bench '^BenchmarkClassifyPane$' -cpu 1 -benchmem -benchtime=250ms -count=6
go test ./internal/harness -run '^$' -bench '^BenchmarkTranscriptUsage$' -cpu 1 -benchmem -benchtime=500ms -count=5
```

The benchmark files keep fixture construction and timed loops separate from behavioral tests. The assignment snapshot tests pair an instrumented registry with the assignment loop so changes in read count and eligibility can be checked together. The two-slot fixture dropped from three registry loads to one per capacity check. The next check sees subsequent membership changes.

## Follow-up on idle screens and quota checks

This comparison starts at the integrated version above (`ef2d2f6e0`). The second pass prefers terminal glyphs over common words when filtering activity, skips unrelated text before mandatory quota phrases and avoids copying an unchanged dialog. The original submissions remain frozen.

| Workload | Previous median | New median | Speedup |
| --- | ---: | ---: | ---: |
| Short Claude idle | 39.67 µs | 3.36 µs | 11.82× |
| Claude idle, last 40 lines | 239.35 µs | 35.70 µs | 6.70× |
| Claude quota prompt | 214.06 µs | 34.57 µs | 6.19× |
| Eight saved screens, warm | 745.81 µs | 426.88 µs | 1.75× |
| Eight saved screens, first batch | 952.80 µs | 682.53 µs | 1.40× |

The geometric mean across all eight synthetic workloads was 2.20×. The five busy and done workloads changed little, ranging from 0.99× to 1.06×. The warm batch used 1,120 allocated bytes, down from 3,648. First use made more allocations (1,087 versus 1,044) with slightly fewer total bytes.

Each warm measurement used six 250 ms runs per version on the same logical CPU, reversing the order every pair. The separate first-use batch ran in 20 new processes per version and excluded process startup. Each batch classified all eight text fixtures under `internal/host/testdata` with an 80-line window. The previous and new versions agreed on 32,000 classification cases, 20,000 additional quota detector results and 80 checks against the saved screens.
