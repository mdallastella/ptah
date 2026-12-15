// Package paths decides where a recording is written.
//
// With no OUTPUT argument, ptah writes to the XDG music directory under
// "ptah/", creating it on first use. A relative OUTPUT resolves against the
// current directory, not the music directory.
package paths

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// ErrExists is returned by Output when the target file already exists and
// overwriting was not forced.
var ErrExists = errors.New("output file already exists (use --force to overwrite)")

// DefaultExt is the extension of the default output file, which selects the
// default format.
const DefaultExt = ".opus"

// maxSlugBytes keeps default file names well under the usual 255-byte limit.
const maxSlugBytes = 100

// Resolver holds the environment that output resolution depends on, so tests
// can supply their own. Use FromOS for the real one.
type Resolver struct {
	Home       string           // user's home directory
	ConfigHome string           // $XDG_CONFIG_HOME; empty means Home/.config
	MusicEnv   string           // $XDG_MUSIC_DIR; overrides user-dirs.dirs when set
	Cwd        string           // directory relative OUTPUTs resolve against
	Now        func() time.Time // clock for the default file name
}

// FromOS returns a Resolver for the current process environment.
func FromOS() (Resolver, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return Resolver{}, fmt.Errorf("paths: home directory: %w", err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return Resolver{}, fmt.Errorf("paths: working directory: %w", err)
	}
	return Resolver{
		Home:       home,
		ConfigHome: os.Getenv("XDG_CONFIG_HOME"),
		MusicEnv:   os.Getenv("XDG_MUSIC_DIR"),
		Cwd:        cwd,
		Now:        time.Now,
	}, nil
}

// MusicDir returns the XDG music directory: $XDG_MUSIC_DIR if set, else
// XDG_MUSIC_DIR from user-dirs.dirs, else ~/Music. Unusable values (not
// absolute, or pointing at the home directory itself, which xdg-user-dirs
// uses to mean "disabled") fall through to the next source.
func (r Resolver) MusicDir() (string, error) {
	if dir, ok := r.usable(r.MusicEnv); ok {
		return dir, nil
	}
	value, err := r.readUserDirs()
	if err != nil {
		return "", err
	}
	if dir, ok := r.usable(value); ok {
		return dir, nil
	}
	return filepath.Join(r.Home, "Music"), nil
}

// usable expands a user-dirs value and reports whether it can be used.
func (r Resolver) usable(value string) (string, bool) {
	switch {
	case value == "$HOME" || strings.HasPrefix(value, "$HOME/"):
		value = r.Home + strings.TrimPrefix(value, "$HOME")
	case !filepath.IsAbs(value):
		return "", false
	}
	value = filepath.Clean(value)
	if value == filepath.Clean(r.Home) {
		return "", false
	}
	return value, true
}

// readUserDirs returns the raw XDG_MUSIC_DIR value from user-dirs.dirs, or ""
// if the file or the key is missing.
func (r Resolver) readUserDirs() (string, error) {
	config := r.ConfigHome
	if config == "" || !filepath.IsAbs(config) {
		config = filepath.Join(r.Home, ".config")
	}
	f, err := os.Open(filepath.Join(config, "user-dirs.dirs"))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("paths: %w", err)
	}
	defer f.Close() //nolint:errcheck // read-only

	value := ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		key, v, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(key) != "XDG_MUSIC_DIR" {
			continue
		}
		value = strings.Trim(strings.TrimSpace(v), `"`) // last one wins, like the shell
	}
	if err := sc.Err(); err != nil {
		return "", fmt.Errorf("paths: reading user-dirs.dirs: %w", err)
	}
	return value, nil
}

// Output returns the absolute path to record to.
//
// An empty arg selects DefaultName(now, slug) in <music dir>/ptah and creates
// that directory. Otherwise slug is ignored and a relative arg resolves
// against Cwd. Unless force is set, an existing file yields ErrExists. This
// check is advisory: the encoder must still open the file exclusively.
func (r Resolver) Output(arg, slug string, force bool) (string, error) {
	var path string
	if arg == "" {
		music, err := r.MusicDir()
		if err != nil {
			return "", err
		}
		dir := filepath.Join(music, "ptah")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", fmt.Errorf("paths: %w", err)
		}
		path = filepath.Join(dir, DefaultName(r.Now(), slug))
	} else {
		path = arg
		if !filepath.IsAbs(path) {
			path = filepath.Join(r.Cwd, path)
		}
		path = filepath.Clean(path)
	}

	if !force {
		if err := CheckFree(path); err != nil {
			return "", err
		}
	}
	return path, nil
}

// CheckFree returns an error wrapping ErrExists if path exists. Like Output's
// check, it is advisory: the encoder must still open the file exclusively.
func CheckFree(path string) error {
	_, err := os.Stat(path)
	switch {
	case err == nil:
		return fmt.Errorf("%s: %w", path, ErrExists)
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("paths: %w", err)
	}
	return nil
}

// PartPath names part n of a split recording: "call.opus" becomes
// "call-001.opus". Numbers past 999 simply get wider.
func PartPath(path string, n int) string {
	ext := filepath.Ext(path)
	return fmt.Sprintf("%s-%03d%s", strings.TrimSuffix(path, ext), n, ext)
}

// Parts lists the existing parts of the split recording named by path: files
// in its directory named <base>-<3 or more digits><ext>, with exactly the same
// extension. path itself and other names are never included. The result is
// sorted by name.
func Parts(path string) ([]string, error) {
	dir, file := filepath.Split(path)
	ext := filepath.Ext(file)
	prefix := strings.TrimSuffix(file, ext) + "-"
	entries, err := os.ReadDir(filepath.Clean(dir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("paths: %w", err)
	}
	var parts []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ext) {
			continue
		}
		digits := strings.TrimSuffix(strings.TrimPrefix(name, prefix), ext)
		if len(name) < len(prefix)+len(ext) || len(digits) < 3 || strings.Trim(digits, "0123456789") != "" {
			continue
		}
		parts = append(parts, filepath.Join(dir, name))
	}
	return parts, nil
}

// DefaultName is the file name used when no OUTPUT is given:
// ptah-YYYYMMDD-HHMMSS.opus, or YYYYMMDD-HHMMSS-<slug>.opus if slug is not
// empty. slug must come from Slugify.
func DefaultName(t time.Time, slug string) string {
	stamp := t.Format("20060102-150405")
	if slug == "" {
		return "ptah-" + stamp + DefaultExt
	}
	return stamp + "-" + slug + DefaultExt
}

// Slugify turns a free-form description into a file name component: lower
// case, accents removed from Latin letters, and every run of characters other
// than letters and digits replaced by one hyphen. Other scripts are kept as
// they are. The result is at most maxSlugBytes long, and empty if s has no
// letters or digits.
func Slugify(s string) string {
	var b strings.Builder
	var base rune    // letter or digit that a following mark belongs to
	pending := false // a separator is due before the next letter or digit
	for _, r := range norm.NFKD.String(s) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if pending && b.Len() > 0 {
				b.WriteByte('-')
			}
			pending = false
			base = r
			b.WriteRune(r)
		case unicode.IsMark(r):
			if base != 0 && !unicode.Is(unicode.Latin, base) {
				b.WriteRune(r)
			}
		default:
			pending = true
			base = 0
		}
	}
	return truncateSlug(strings.ToLower(norm.NFC.String(b.String())))
}

// truncateSlug cuts slug to maxSlugBytes, between words if possible.
func truncateSlug(slug string) string {
	if len(slug) <= maxSlugBytes {
		return slug
	}
	// Looking one byte further finds a hyphen right after a word that fits.
	if i := strings.LastIndexByte(slug[:maxSlugBytes+1], '-'); i > 0 {
		return slug[:i]
	}
	end := maxSlugBytes
	for !utf8.RuneStart(slug[end]) {
		end--
	}
	return slug[:end]
}
