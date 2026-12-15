# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

ptah is a Go CLI that records meetings/calls from PipeWire: the default sink's output (monitor) and the default microphone, mixed to mono into one file. Module: `github.com/mdallastella/ptah`.

Status: greenfield. The design below is decided; the Makefile, CI workflow and packages may not exist yet — create them to match rather than assuming they exist.

## Build & test

- `make build` / `make test` / `make lint` (golangci-lint) / `make test-integration`
- Build requires `CGO_ENABLED=1` and dev headers for `libpipewire-0.3` and `libsndfile` (CI: `libpipewire-0.3-dev libsndfile1-dev`).
- Use the make targets: PipeWire ≥ 1.x adds `-fno-strict-overflow` to its pkg-config cflags, which cgo rejects unless `CGO_CFLAGS_ALLOW=-fno-strict-overflow` is set (the Makefile and CI set it). Plain `go test ./...` fails with "invalid flag in pkg-config --cflags" without it. Never drop the flag: PipeWire's inline headers rely on wrapping overflow.
- C code in `internal/pw` and `internal/sndfile` must also compile against the CI runner's libpipewire 0.3.48 and libsndfile 1.0.31; check new symbols exist there.
- Integration tests use `//go:build integration`, need a running PipeWire, and create temporary null-sink nodes they pin to by name (`pw.Config.Sink/Source`), so they never change the user's default devices. They run locally only, never in CI. Use mono null *sinks* as stand-in microphones: WirePlumber won't route `pw-cat` playback into a source node.
- Unit tests must not need PipeWire: test pure-Go packages with fakes of the `internal/pw` / `internal/sndfile` interfaces.

## Architecture invariants

- cgo lives ONLY in `internal/pw` (capture) and `internal/sndfile` (encoding), each behind a Go interface. All other packages are pure Go.
- Capture is one `pw_filter` node with three input ports: `mic`, `system_FL`, `system_FR`. ptah creates/destroys its own links (link-factory + registry); it does not rely on wireplumber autoconnect. Do not switch to two `pw_stream`s — a single filter keeps sources in one graph cycle, so PipeWire handles clock drift and buffers arrive sample-aligned.
- The filter's process callback runs on PipeWire's realtime thread: C code only copies samples into a lock-free ring buffer. Never call into Go, allocate, lock or log from it.
- Devices follow the system defaults: watch `default.audio.sink` / `default.audio.source` in PipeWire metadata and relink on change, without restarting the recording (a short gap is acceptable). No device-pinning flags in v1.
- Request `node.rate = 1/48000`; if the graph runs at another rate (or changes mid-recording), resample in Go. Everything downstream of `internal/pw` is **mono float32 @ 48 kHz**.
- Mix: apply `--mic-gain` / `--system-gain` (dB), sum (system FL+FR downmixed), then a soft limiter. No AGC/normalization.
- Encoding via libsndfile; format chosen by output extension: `.opus` (default, 32k), `.flac`, `.wav`.
- Durability: SIGINT/SIGTERM drains the ring buffer and closes the file cleanly (exit 0); a second Ctrl-C forces exit. Enable `SFC_SET_UPDATE_HEADER_AUTO` and fsync every few seconds so a killed process leaves a playable file.

## CLI (cobra)

- `ptah record [OUTPUT] [--description] [--bitrate] [--mic-gain] [--system-gain] [--duration] [-t/--split] [-q] [--force]`, `ptah devices`, `ptah version`.
- `--split` cuts by audio time (sample count, sample-exact) into `<base>-NNN<ext>` parts, numbered even when there is only one; `--duration` caps the total. Existing `<base>-NNN<ext>` parts are refused up front, or deleted as the last validation step with `--force`. Done by `internal/split`, an `Encoder` wrapper; `recorder` knows nothing about parts.
- Default output: `$XDG_MUSIC_DIR/ptah/ptah-YYYYMMDD-HHMMSS.opus`, or `YYYYMMDD-HHMMSS-<slug>.opus` with `--description` (an error together with OUTPUT) — read `XDG_MUSIC_DIR` from `~/.config/user-dirs.dirs`, fall back to `~/Music`; create the directory on first use. A relative OUTPUT resolves against the current directory, not the music dir.
- Refuse to overwrite an existing file without `--force`. A live level meter for both sources goes to stderr (suppressed by `-q`).

## CI & conventions

- GitHub Actions: lint + test on every push/PR; on `v*` tags build a linux/amd64 binary on `ubuntu-22.04` (for glibc compatibility — don't bump the runner casually) and attach it plus checksums to the GitHub Release. The binary is dynamically linked; libpipewire cannot be statically linked.
- Commits follow Conventional Commits (`feat:`, `fix:`, `chore:`, …).
