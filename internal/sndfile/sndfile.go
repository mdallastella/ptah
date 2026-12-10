// Package sndfile writes ptah's mono float32 stream to .opus, .flac or .wav
// files through libsndfile.
//
// Keep it compatible with libsndfile 1.0.31 (the CI and release runner,
// ubuntu-22.04): commands added later, such as SFC_SET_BITRATE_MODE, are not
// available there.
package sndfile

/*
#cgo pkg-config: sndfile
#include <stdlib.h>
#include <sndfile.h>

static int set_double(SNDFILE *sf, int cmd, double v) {
	return sf_command(sf, cmd, &v, sizeof v);
}
static int set_bool(SNDFILE *sf, int cmd, int v) {
	return sf_command(sf, cmd, NULL, v);
}
*/
import "C"

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unsafe"
)

// Format is an output file format.
type Format int

// Supported formats. Opus is lossy; FLAC and WAV store 16-bit PCM.
const (
	Opus Format = iota + 1
	FLAC
	WAV
)

func (f Format) String() string {
	switch f {
	case Opus:
		return "opus"
	case FLAC:
		return "flac"
	case WAV:
		return "wav"
	}
	return fmt.Sprintf("Format(%d)", int(f))
}

func (f Format) sfFormat() C.int {
	switch f {
	case Opus:
		return C.SF_FORMAT_OGG | C.SF_FORMAT_OPUS
	case FLAC:
		return C.SF_FORMAT_FLAC | C.SF_FORMAT_PCM_16
	case WAV:
		return C.SF_FORMAT_WAV | C.SF_FORMAT_PCM_16
	}
	return 0
}

// FormatFromPath picks the format from the file extension (case-insensitive).
func FormatFromPath(path string) (Format, error) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".opus":
		return Opus, nil
	case ".flac":
		return FLAC, nil
	case ".wav":
		return WAV, nil
	}
	return 0, fmt.Errorf("sndfile: unsupported extension %q (use .opus, .flac or .wav)", filepath.Ext(path))
}

// Opus bitrate limits accepted by libsndfile, in bits per second (mono).
const (
	MinBitrate     = 6000
	MaxBitrate     = 256000
	DefaultBitrate = 32000
)

// Options configures Create. The zero value means: format from the file
// extension, 48 kHz, DefaultBitrate, and fail if the file exists.
type Options struct {
	Format  Format // 0: from the extension
	Rate    int    // Hz; 0 means 48000. Opus accepts 8/12/16/24/48 kHz.
	Bitrate int    // Opus only, bits per second; 0 means DefaultBitrate
	Force   bool   // overwrite an existing file instead of failing
}

// Writer writes a mono float32 stream to a file. It is not safe for
// concurrent use. Samples are expected in [-1, 1]; values outside are
// clipped, never wrapped.
type Writer struct {
	sf     *C.SNDFILE
	file   *os.File
	format Format
}

// Create creates path and returns a Writer for it. The file is created with
// O_EXCL unless opt.Force is set, so an existing recording is never
// overwritten by accident; that error matches fs.ErrExist.
func Create(path string, opt Options) (*Writer, error) {
	if opt.Format == 0 {
		f, err := FormatFromPath(path)
		if err != nil {
			return nil, err
		}
		opt.Format = f
	}
	if opt.Rate == 0 {
		opt.Rate = 48000
	}
	if opt.Bitrate == 0 {
		opt.Bitrate = DefaultBitrate
	}
	if opt.Format == Opus && (opt.Bitrate < MinBitrate || opt.Bitrate > MaxBitrate) {
		return nil, fmt.Errorf("sndfile: opus bitrate %d out of range (%d..%d)", opt.Bitrate, MinBitrate, MaxBitrate)
	}

	flags := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if opt.Force {
		flags = os.O_WRONLY | os.O_CREATE | os.O_TRUNC
	}
	file, err := os.OpenFile(path, flags, 0o644)
	if err != nil {
		return nil, fmt.Errorf("sndfile: %w", err)
	}

	info := C.SF_INFO{
		samplerate: C.int(opt.Rate),
		channels:   1,
		format:     opt.Format.sfFormat(),
	}
	sf := C.sf_open_fd(C.int(file.Fd()), C.SFM_WRITE, &info, C.SF_FALSE)
	if sf == nil {
		msg := C.GoString(C.sf_strerror(nil))
		_ = file.Close()
		_ = os.Remove(path)
		return nil, fmt.Errorf("sndfile: open %s as %s: %s", path, opt.Format, msg)
	}
	w := &Writer{sf: sf, file: file, format: opt.Format}

	// libsndfile converts float to 16-bit PCM; without clipping, a sample of
	// exactly 1.0 would wrap to full negative scale.
	C.set_bool(sf, C.SFC_SET_CLIPPING, C.SF_TRUE)
	if opt.Format == WAV {
		// Keep the header valid after every write, so a killed recording
		// still opens everywhere.
		C.set_bool(sf, C.SFC_SET_UPDATE_HEADER_AUTO, C.SF_TRUE)
	}
	if opt.Format == Opus {
		if C.set_double(sf, C.SFC_SET_COMPRESSION_LEVEL, C.double(opusLevel(opt.Bitrate))) != C.SF_TRUE {
			err := w.lastError("set opus bitrate")
			_ = w.Close()
			_ = os.Remove(path)
			return nil, err
		}
	}
	return w, nil
}

// opusLevel inverts libsndfile's mapping (identical in 1.0.31 and 1.2.x):
// bitrate = (int)((1 - level) * 250000 + 6000) per channel. The half-bit
// offset makes the truncation land exactly on the requested bitrate.
func opusLevel(bitrate int) float64 {
	return 1 - (float64(bitrate-MinBitrate)+0.5)/250000
}

// Format reports the format being written.
func (w *Writer) Format() Format { return w.format }

// Write appends samples to the file.
func (w *Writer) Write(samples []float32) error {
	if w.sf == nil {
		return errors.New("sndfile: write after close")
	}
	if len(samples) == 0 {
		return nil
	}
	n := C.sf_writef_float(w.sf, (*C.float)(unsafe.Pointer(&samples[0])), C.sf_count_t(len(samples)))
	if int(n) != len(samples) {
		return w.lastError(fmt.Sprintf("wrote %d of %d samples", int(n), len(samples)))
	}
	return nil
}

// Sync flushes buffered data to disk. A partly filled Ogg page (Opus) stays
// buffered until it is complete or the Writer closes.
func (w *Writer) Sync() error {
	if w.sf == nil {
		return errors.New("sndfile: sync after close")
	}
	C.sf_write_sync(w.sf)
	if err := w.file.Sync(); err != nil {
		return fmt.Errorf("sndfile: %w", err)
	}
	return nil
}

// Close finalises the file (headers, last Ogg page) and closes it. Calling
// Close more than once is harmless.
func (w *Writer) Close() error {
	if w.sf == nil {
		return nil
	}
	var errs []error
	if rc := C.sf_close(w.sf); rc != 0 {
		errs = append(errs, fmt.Errorf("sndfile: close: %s", C.GoString(C.sf_error_number(rc))))
	}
	w.sf = nil
	if err := w.file.Close(); err != nil {
		errs = append(errs, fmt.Errorf("sndfile: %w", err))
	}
	return errors.Join(errs...)
}

func (w *Writer) lastError(what string) error {
	return fmt.Errorf("sndfile: %s: %s", what, C.GoString(C.sf_strerror(w.sf)))
}

// Info describes a file read by Read.
type Info struct {
	Rate     int
	Channels int
	Frames   int
}

// Read decodes a whole file to interleaved float32 samples. It exists for
// tests (cgo cannot be used in _test.go files) and is not meant for long
// recordings.
func Read(path string) ([]float32, Info, error) {
	cpath := C.CString(path)
	defer C.free(unsafe.Pointer(cpath))
	var info C.SF_INFO
	sf := C.sf_open(cpath, C.SFM_READ, &info)
	if sf == nil {
		return nil, Info{}, fmt.Errorf("sndfile: open %s: %s", path, C.GoString(C.sf_strerror(nil)))
	}
	defer C.sf_close(sf)

	out := Info{Rate: int(info.samplerate), Channels: int(info.channels)}
	var samples []float32
	buf := make([]float32, 4096*out.Channels)
	for {
		n := int(C.sf_readf_float(sf, (*C.float)(unsafe.Pointer(&buf[0])), C.sf_count_t(4096)))
		if n <= 0 {
			break
		}
		samples = append(samples, buf[:n*out.Channels]...)
		out.Frames += n
	}
	return samples, out, nil
}
