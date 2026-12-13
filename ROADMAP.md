# Belgi simplification roadmap

Baseline: v0.4.0. Keep all public APIs, features and observable behavior. Use small private helpers where they remove repetition or clarify a responsibility. Avoid new dependencies and speculative abstractions. Judge each change by readability, correctness and measured performance.

Work through one phase at a time. After each phase, record results here and pause for review before continuing.

## 1. Reduce duplication

- [x] Share styled segment clipping between `widget.Fit` and `widget.Clip`. Preserve empty segments, plain padding, ellipsis styling and wide glyph boundaries.
- [x] Review repeated cleaning and measurement in `term/width.go` and `widget/layout.go`. Keep public functions safe on raw input.
- [x] Simplify editor insertion and repeated glyph traversal in `widget/editor.go`. Preserve cursor placement, scrolling, paste validation and limits.
- [x] Consolidate repeated cell handling in `term/render.go` where useful. Keep rendering changes small until phase 2.

**Phase 1 complete.** Fit and Clip now share the clipping loop. Width and Cut share a glyph walk. The editor reuses cursor measurements and SetText uses Paste. The renderer names the second cell of a wide glyph explicitly. Public width functions still clean raw input.

Vet, unit tests, race tests and editor fuzzing passed. Public documentation for both packages matched v0.4.0. Allocation counts matched across all 17 benchmark cases. In one local comparison, typing and backspacing took 5.4 µs per operation versus 14.7 µs before, and resizing the editor took 10.1 µs versus 24.9 µs. Timings vary by run.

## 2. Simplify rendering

- [x] Separate building a row, writing changed cells, positioning the cursor and handling flush errors in `term/render.go`.
- [x] Check wide and combining characters, unchanged frames, cursor visibility, sixel invalidation and full repaint after a failed write.
- [x] Benchmark allocations before deciding whether buffer reuse is worthwhile.

**Phase 2 complete.** The renderer builds one row at a time and reuses the previous row after comparing it. Cursor placement and flush recovery remain separate. A failed flush invalidates the cached frame.

Vet, unit tests and race tests passed. A temporary comparison against c29323e produced identical output, repaint flags and cached cells for 10,000 generated frames. Public term documentation matched. In BenchmarkDraw on a 120×40 terminal, unchanged frames went from 41 allocations (about 165 KB) to 1 (4 KB), single-cell changes from 43 to 3 and full repaints from 221 to 181.

## 3. Organize input handling

- [x] Separate event delivery and timeouts (`input.go`), byte decoding (`decode.go`) and paste handling (`paste.go`). Keep mouse decoding in `mouse.go`.
- [x] Group related state and simplify partial-sequence deadlines and paste-marker checks.
- [x] Check split UTF-8, delayed Escape, malformed input, mouse reports, paste limits, interrupted pastes and queued events during handoff or discard.

**Phase 3 complete.** Event delivery stays in `input.go`. Byte decoding and partial-sequence deadlines live in `decode.go`. Paste handling lives in `paste.go`, with a shared helper for split markers. Input state now resets as one unit.

A new test covers incomplete UTF-8 and delayed paste openers. A temporary comparison against 3735558 matched events, delays and buffered state across 100,000 generated steps. Public term documentation matched. Vet, tests, race checks and the existing benchmarks passed.

## 4. Clarify terminal lifecycle

- [x] Review ownership, synchronization and error paths across `term.go`, `run.go`, `signals.go`, `output.go` and `wake.go`.
- [x] Share identical cleanup steps while preserving the different failure behavior of temporary handoff and final shutdown.
- [x] Check signal handling, foreground jobs, stalled output, concurrent wakes and terminal restoration.

**Phase 4 complete.** Startup failures and shutdown share output descriptor cleanup. Normal and emergency resets share a bounded write. Both command paths restore terminal settings through one defer. A failed handoff leaves the session active. Final shutdown still releases resources after a restore failure.

Public term documentation matched b97e758. Vet, unit tests, race tests and benchmarks passed. The new tests for concurrent wake and close, failed handoff and borrowed output passed 50 runs under the race detector. Rendering allocation counts matched the previous commit in a side-by-side check. Timings varied on both builds.

## 5. Improve tests and documentation

- [x] Consolidate repeated pseudo-terminal fixtures and use table-driven tests where they improve clarity.
- [x] Add input decoding and rendering benchmarks. Review comments and README examples against actual behavior.
- [x] Compare exported declarations and behavior with v0.4.0. Keep all regression coverage.

**Phase 5 complete.** Shared pseudo-terminal and pipe helpers now cover setup and cleanup. The stalled-output cases share a table. Six input benchmarks complement the three rendering cases from phase 2. The README examples handle quit events and explain paste loss and terminal handoff.

Vet, tests, race checks and benchmarks passed. Both packages matched the public declarations in v0.4.0. The current regression suite also passed on a temporary v0.4.0 checkout after adapting the private input test fixture to the old type. All eight README Go blocks compiled with the required context and placeholder application functions. The quick start ran and restored the terminal on quit in a pseudo-terminal.

## 6. Verify consumers

Use a temporary Go workspace pointing at this checkout. Leave the applications' module files and version pins unchanged.

- [x] Raf — PDF previews, resizing, filtering and editor handoff.
- [x] Yurt — passphrase entry, paste validation, external commands and background wake.
- [x] Gungen — calendar rendering, input and stalled-output recovery.
- [x] Isim — clipping, navigation and rename confirmations.
- [x] Build and test each consumer. Review compatibility before considering a patch release.

**Phase 6 complete.** All four applications built against local Belgi at 32c9a99 in a temporary Go workspace. Vet, unit tests and race tests passed across all five modules. Belgi benchmarks passed. Checksums confirmed that all module files and version pins stayed unchanged, including Isim's v0.3.0 pin.

Pseudo-terminal checks used isolated data. Raf emitted sixel previews before and after resizing, filtered papers and handed off to an editor command. Yurt redrew after a background Git check, ran an editor command, rejected a modified paste and kept test passphrase text hidden. Gungen discarded a queued quit after a forced output stall, switched between all four views and accepted a pasted filter. Isim clipped a narrow status line and handled navigation, cancellation and a confirmed rename of a temporary file.

No compatibility blocker surfaced for a patch release. The sixel check verified the output stream only. Visual inspection on a sixel terminal remains a separate check.

## Verification for each phase

Add regression tests before changing tricky behavior. Compare with the baseline and investigate meaningful changes in allocations or latency.

```sh
go vet ./...
go test ./...
go test -race ./...
go test -run '^$' -bench=. -benchmem ./...
```
