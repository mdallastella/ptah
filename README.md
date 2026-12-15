# ptah

Record meetings and calls on Linux. ptah captures what you hear (your default
output device) and what you say (your default microphone) from PipeWire, mixes
them to mono, and writes one `.opus`, `.flac` or `.wav` file.

```console
$ ptah record standup.opus
recording to /home/you/standup.opus (Ctrl-C to stop)
● 00:12:34  mic ▕█████▌    ▏  sys ▕███       ▏  → standup.opus
```

- **Follows your devices.** Plug in a headset or switch outputs mid-call and
  ptah moves with the system default, without stopping the recording.
- **Stays in sync for hours.** Both sources are captured in the same PipeWire
  graph cycle, so they can't drift apart, even on different devices.
- **Hard to lose.** Ctrl-C finishes the file properly, the file is flushed to
  disk every few seconds, and an existing file is never overwritten unless you
  pass `--force`.
- **Small files.** The default is Opus at 32 kbps, about 14 MB per hour.

## Requirements

- Linux with **PipeWire** (with `pipewire-pulse` or WirePlumber, as on most
  current desktops)
- glibc 2.34 or newer
- The shared libraries `libpipewire-0.3` and `libsndfile`, which nearly every
  PipeWire desktop already has

| Distribution  | Runtime packages | Extra packages to build from source |
|---------------|------------------|-------------------------------------|
| Arch          | `pipewire libsndfile` | none (headers included) |
| Debian/Ubuntu | `libpipewire-0.3-0t64 libsndfile1` (`libpipewire-0.3-0` on Ubuntu 22.04 / Debian 12) | `libpipewire-0.3-dev libsndfile1-dev` |
| Fedora        | `pipewire-libs libsndfile` | `pipewire-devel libsndfile-devel` |

Building from source also needs Go 1.27 or newer. Distribution packages are
often older; see [go.dev/dl](https://go.dev/dl/).

## Install

### Prebuilt binary (linux/amd64)

Download `ptah-<version>-linux-amd64` and `SHA256SUMS` from the
[releases page](https://github.com/mdallastella/ptah/releases), then:

```sh
sha256sum -c SHA256SUMS
install -m 755 ptah-*-linux-amd64 ~/.local/bin/ptah
```

### From source

Requires Go 1.27 or newer and the build packages listed above.

```sh
git clone https://github.com/mdallastella/ptah.git
cd ptah
make build          # produces bin/ptah
```

## Usage

```sh
ptah record                        # ~/Music/ptah/ptah-20261210-093000.opus
ptah record --description "Weekly Standup"
                                   # ~/Music/ptah/20261210-093000-weekly-standup.opus
ptah record call.opus              # ./call.opus
ptah record call.flac              # lossless, 16-bit
ptah record call.opus --bitrate 64k
ptah record --duration 1h30m       # stop by itself
ptah record call.opus -t 30m       # call-001.opus, call-002.opus, … 30 min each
ptah record --mic-gain 6           # boost a quiet microphone by 6 dB
ptah devices                       # what would be recorded
```

Stop with **Ctrl-C**. ptah drains what's left, closes the file and prints where
it saved it. Pressing Ctrl-C a second time quits at once; the file is still
playable, though it may lose its last second.

### Output

- **Format** comes from the extension: `.opus` (default), `.flac` or `.wav`.
  FLAC and WAV store 16-bit PCM. Everything is mono at 48 kHz.
- **Without OUTPUT**, ptah writes to the `ptah` folder inside your music
  directory (`$XDG_MUSIC_DIR`, usually `~/Music`) and creates the folder if
  needed. A relative OUTPUT is relative to the current directory.
- **`--description`** puts a short description in that automatic file name, in
  lower case with hyphens: `20261210-093000-weekly-standup.opus`. It can't be
  combined with OUTPUT.
- **An existing file is never overwritten** unless you pass `--force`.
- **`-t`/`--split`** starts a new file every so much audio, e.g. `-t 30m`.
  Every part gets a number, even if there's only one: `call-001.opus`,
  `call-002.opus`, … The cuts fall on exact samples, so the parts play back to
  back without a gap, and each finished part is announced as it closes.
  `--duration` still limits the whole recording. If parts of that name already
  exist, ptah refuses to start; with `--force` it deletes all of them first,
  so the new set isn't mixed with an older recording.

### Flags for `ptah record`

| Flag | Default | Meaning |
|------|---------|---------|
| `--description` | none | Describe the recording in its automatic file name |
| `--bitrate` | `32k` | Opus bitrate, `6k` to `256k`. Opus only. |
| `--mic-gain` | `0` | Microphone gain in dB |
| `--system-gain` | `0` | Gain for what you hear, in dB |
| `--duration` | none | Stop after this long, e.g. `45m`, `1h30m` |
| `-t`, `--split` | off | Start a new file every so long, e.g. `30m` (at least `1s`) |
| `-q`, `--quiet` | off | No status output |
| `--force` | off | Overwrite OUTPUT if it exists; with `--split`, delete its old parts |

### The status line

While recording in a terminal, ptah redraws one line on stderr:

```
● 00:12:34  mic ▕█████▌    ▏  sys ▕███       ▏  → standup.opus  ⚠ no microphone
```

The bars show peak level from −60 to 0 dBFS. A row of dashes means that source
isn't connected, which is different from silence. Warnings appear when there's
no microphone or output device, or when audio was dropped because the system
was too busy.

### Converting to WebM

Some players and upload forms want `.webm`. [ffmpeg](https://ffmpeg.org/) can
convert a recording:

```sh
# Opus: copies the audio as is, so it's fast and loses no quality
ffmpeg -i call.opus -c:a copy call.webm

# FLAC: WebM can't hold FLAC, so encode it to Opus
ffmpeg -i call.flac -c:a libopus -b:a 32k call.webm
```

Raise `-b:a` (e.g. `64k`) for higher quality and a larger file.

### Checking devices

`ptah devices` shows which devices ptah would record, whether it can connect to
them, and the PipeWire graph rate:

```console
$ ptah devices
output  alsa_output.usb-Headset-00.analog-stereo
mic     alsa_input.usb-Headset-00.mono-fallback
rate    48000 Hz
```

It connects to both devices for a moment, so your microphone-in-use indicator
may light up briefly.

## Behaviour worth knowing

- **ptah records the system defaults.** To record another device, make it the
  default (in your desktop's sound settings, `pavucontrol` or
  `wpctl set-default`). Changing it during a recording switches over
  immediately, with at most a short gap.
- **A device that disappears is recorded as silence** until the default
  changes or the device comes back. The recording doesn't stop.
- **Everything the output device plays is recorded,** including notification
  sounds and music, not just the call.
- **If PipeWire itself restarts,** ptah saves what it has, closes the file and
  exits with an error.
- **The graph rate doesn't matter.** ptah asks PipeWire for 48 kHz and
  resamples itself if it gets something else.

## Development

```sh
make build              # bin/ptah
make test               # unit tests, no PipeWire needed
make test-integration   # needs a running PipeWire; see below
make lint               # golangci-lint
```

Use the make targets rather than plain `go` commands. PipeWire 1.x adds
`-fno-strict-overflow` to its compiler flags, which cgo rejects unless
`CGO_CFLAGS_ALLOW=-fno-strict-overflow` is set, and the Makefile sets it. For
plain `go` commands and editor tooling, set it once:

```sh
go env -w CGO_CFLAGS_ALLOW=-fno-strict-overflow
```

The integration tests create temporary virtual devices, play test tones into
them and record those. They never use or change your real default devices, and
they clean up after themselves. CI runs only the unit tests.

### Layout

| Package | Purpose |
|---------|---------|
| `cmd/ptah` | Command line, status line, signal handling |
| `internal/recorder` | Pipeline: capture → resample → mix → encode |
| `internal/pw` | PipeWire capture (cgo) and device-linking policy |
| `internal/sndfile` | Opus/FLAC/WAV encoding through libsndfile (cgo) |
| `internal/mix` | Gain, mono mix and soft limiter |
| `internal/resample` | Sample-rate conversion to 48 kHz |
| `internal/paths` | Output location, part names and overwrite protection |
| `internal/split` | Cutting the stream into numbered parts |

Only `internal/pw` and `internal/sndfile` use cgo. The C code must also build
against the oldest library versions in CI: libpipewire 0.3.48 and libsndfile
1.0.31 (Ubuntu 22.04).

### Releases

Pushing a `v*` tag builds a linux/amd64 binary on Ubuntu 22.04 and publishes it
with checksums as a GitHub Release. Commits follow
[Conventional Commits](https://www.conventionalcommits.org/).

## License

MIT, see [LICENSE](LICENSE).
