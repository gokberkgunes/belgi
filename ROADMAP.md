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

- [ ] Separate building a row, writing changed cells, positioning the cursor and handling flush errors in `term/render.go`.
- [ ] Check wide and combining characters, unchanged frames, cursor visibility, sixel invalidation and full repaint after a failed write.
- [ ] Benchmark allocations before deciding whether buffer reuse is worthwhile.

## 3. Organize input handling

- [ ] Separate event delivery and timeouts (`input.go`), byte decoding (`decode.go`) and paste handling (`paste.go`). Keep mouse decoding in `mouse.go`.
- [ ] Group related state and simplify partial-sequence deadlines and paste-marker checks.
- [ ] Check split UTF-8, delayed Escape, malformed input, mouse reports, paste limits, interrupted pastes and queued events during handoff or discard.

## 4. Clarify terminal lifecycle

- [ ] Review ownership, synchronization and error paths across `term.go`, `run.go`, `signals.go`, `output.go` and `wake.go`.
- [ ] Share identical cleanup steps while preserving the different failure behavior of temporary handoff and final shutdown.
- [ ] Check signal handling, foreground jobs, stalled output, concurrent wakes and terminal restoration.

## 5. Improve tests and documentation

- [ ] Consolidate repeated pseudo-terminal fixtures and use table-driven tests where they improve clarity.
- [ ] Add input decoding and rendering benchmarks. Review comments and README examples against actual behavior.
- [ ] Compare exported declarations and behavior with v0.4.0. Keep all regression coverage.

## 6. Verify consumers

Use a temporary Go workspace pointing at this checkout. Leave the applications' module files and version pins unchanged.

- [ ] Raf — PDF previews, resizing, filtering and editor handoff.
- [ ] Yurt — passphrase entry, paste validation, external commands and background wake.
- [ ] Gungen — calendar rendering, input and stalled-output recovery.
- [ ] Isim — clipping, navigation and rename confirmations.
- [ ] Build and test each consumer. Review compatibility before considering a patch release.

## Verification for each phase

Add regression tests before changing tricky behavior. Compare with the baseline and investigate meaningful changes in allocations or latency.

```sh
go vet ./...
go test ./...
go test -race ./...
go test -run '^$' -bench=. -benchmem ./...
```
