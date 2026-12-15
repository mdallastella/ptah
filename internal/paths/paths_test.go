package paths

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var fixedNow = time.Date(2026, 12, 9, 16, 18, 5, 0, time.Local)

// newResolver returns a Resolver rooted in a fresh temp home, optionally with
// a user-dirs.dirs file containing userDirs.
func newResolver(t *testing.T, userDirs string) Resolver {
	t.Helper()
	home := t.TempDir()
	if userDirs != "" {
		cfg := filepath.Join(home, ".config")
		if err := os.MkdirAll(cfg, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cfg, "user-dirs.dirs"), []byte(userDirs), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return Resolver{
		Home: home,
		Cwd:  filepath.Join(home, "work"),
		Now:  func() time.Time { return fixedNow },
	}
}

func TestMusicDir(t *testing.T) {
	tests := []struct {
		name     string
		userDirs string
		env      string
		want     string // relative to home, or absolute
	}{
		{"no file falls back to ~/Music", "", "", "Music"},
		{"key missing falls back", "XDG_DESKTOP_DIR=\"$HOME/Desktop\"\n", "", "Music"},
		{"$HOME-relative value", "XDG_MUSIC_DIR=\"$HOME/Musica\"\n", "", "Musica"},
		{"absolute value", "XDG_MUSIC_DIR=\"/srv/audio\"\n", "", "/srv/audio"},
		{"comments and spacing", "# written by xdg-user-dirs-update\n  XDG_MUSIC_DIR=\"$HOME/Audio\"  \n", "", "Audio"},
		{"last assignment wins", "XDG_MUSIC_DIR=\"$HOME/A\"\nXDG_MUSIC_DIR=\"$HOME/B\"\n", "", "B"},
		{"$HOME alone means disabled", "XDG_MUSIC_DIR=\"$HOME/\"\n", "", "Music"},
		{"relative value is ignored", "XDG_MUSIC_DIR=\"Musica\"\n", "", "Music"},
		{"env overrides file", "XDG_MUSIC_DIR=\"$HOME/Musica\"\n", "/mnt/rec", "/mnt/rec"},
		{"unusable env falls through to file", "XDG_MUSIC_DIR=\"$HOME/Musica\"\n", "relative", "Musica"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newResolver(t, tt.userDirs)
			r.MusicEnv = tt.env
			want := tt.want
			if !filepath.IsAbs(want) {
				want = filepath.Join(r.Home, want)
			}
			got, err := r.MusicDir()
			if err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

func TestMusicDirHonoursConfigHome(t *testing.T) {
	r := newResolver(t, "XDG_MUSIC_DIR=\"$HOME/Ignored\"\n")
	r.ConfigHome = t.TempDir()
	if err := os.WriteFile(filepath.Join(r.ConfigHome, "user-dirs.dirs"),
		[]byte("XDG_MUSIC_DIR=\"$HOME/FromConfigHome\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := r.MusicDir()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(r.Home, "FromConfigHome"); got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestOutputDefault(t *testing.T) {
	r := newResolver(t, "XDG_MUSIC_DIR=\"$HOME/Musica\"\n")
	got, err := r.Output("", "", false)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(r.Home, "Musica", "ptah", "ptah-20261209-161805.opus")
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if fi, err := os.Stat(filepath.Dir(want)); err != nil || !fi.IsDir() {
		t.Errorf("default directory not created: %v", err)
	}
}

func TestOutputArg(t *testing.T) {
	r := newResolver(t, "")
	tests := []struct{ arg, want string }{
		{"call.opus", filepath.Join(r.Cwd, "call.opus")},
		{"sub/../call.wav", filepath.Join(r.Cwd, "call.wav")},
		{"/tmp/x/call.flac", "/tmp/x/call.flac"},
	}
	for _, tt := range tests {
		got, err := r.Output(tt.arg, "", false)
		if err != nil {
			t.Fatalf("Output(%q): %v", tt.arg, err)
		}
		if got != tt.want {
			t.Errorf("Output(%q) = %q, want %q", tt.arg, got, tt.want)
		}
	}
	if _, err := os.Stat(filepath.Join(r.Home, "Music")); !os.IsNotExist(err) {
		t.Errorf("explicit OUTPUT must not create the music directory")
	}
}

func TestOutputExisting(t *testing.T) {
	r := newResolver(t, "")
	r.Cwd = t.TempDir()
	existing := filepath.Join(r.Cwd, "call.opus")
	if err := os.WriteFile(existing, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Output("call.opus", "", false); !errors.Is(err, ErrExists) {
		t.Errorf("without force: got %v, want ErrExists", err)
	}
	got, err := r.Output("call.opus", "", true)
	if err != nil || got != existing {
		t.Errorf("with force: got %q, %v; want %q, nil", got, err, existing)
	}
}

func TestOutputDefaultWithSlug(t *testing.T) {
	r := newResolver(t, "")
	got, err := r.Output("", "weekly-standup", false)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(r.Home, "Music", "ptah", "20261209-161805-weekly-standup.opus")
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestDefaultName(t *testing.T) {
	for slug, want := range map[string]string{
		"":               "ptah-20261209-161805.opus",
		"weekly-standup": "20261209-161805-weekly-standup.opus",
	} {
		if got := DefaultName(fixedNow, slug); got != want {
			t.Errorf("DefaultName(%q) = %q, want %q", slug, got, want)
		}
	}
}

func TestSlugify(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"words", "Weekly Standup", "weekly-standup"},
		{"punctuation runs", "  Q4: budget -- (final!) ", "q4-budget-final"},
		{"accents", "Perché no? Über Ñandú", "perche-no-uber-nandu"},
		{"decomposed accents", "Perche\u0301", "perche"},
		{"path separators", "../a/b", "a-b"},
		{"dots and control characters", "v1.2\n\x00x", "v1-2-x"},
		{"non-Latin", "Йога 会議 ガイド", "йога-会議-ガイド"},
		{"vowel signs", "हिन्दी", "हिन्दी"},
		{"invalid UTF-8", "a\xffb", "a-b"},
		{"empty", "", ""},
		{"only symbols", " -/!? ", ""},
		{"only a mark", "\u0301", ""},
		{"exactly the limit", strings.Repeat("a", 100), strings.Repeat("a", 100)},
		{"cut between words", strings.Repeat("a", 60) + " " + strings.Repeat("b", 60), strings.Repeat("a", 60)},
		{"last word just fits", strings.Repeat("a", 100) + " b", strings.Repeat("a", 100)},
		{"cut a long word", strings.Repeat("a", 120), strings.Repeat("a", 100)},
		{"cut at a rune boundary", strings.Repeat("会", 40), strings.Repeat("会", 33)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Slugify(tt.in); got != tt.want {
				t.Errorf("Slugify(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestPartPath(t *testing.T) {
	for _, c := range []struct {
		path string
		n    int
		want string
	}{
		{"/m/call.opus", 1, "/m/call-001.opus"},
		{"/m/ptah-20261209-161805.opus", 42, "/m/ptah-20261209-161805-042.opus"},
		{"/m/a.b.flac", 999, "/m/a.b-999.flac"},
		{"/m/long.wav", 1000, "/m/long-1000.wav"},
	} {
		if got := PartPath(c.path, c.n); got != c.want {
			t.Errorf("PartPath(%q, %d) = %q, want %q", c.path, c.n, got, c.want)
		}
	}
}

func TestParts(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{
		"call-001.opus", "call-002.opus", "call-1000.opus", // parts
		"call.opus", "call-001.flac", "call-01.opus", "call-notes.opus",
		"call-001.opus.bak", "call-x001.opus", "calls-001.opus", "other-001.opus",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(dir, "call-003.opus"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := Parts(filepath.Join(dir, "call.opus"))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"call-001.opus", "call-002.opus", "call-1000.opus"}
	if len(got) != len(want) {
		t.Fatalf("Parts = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != filepath.Join(dir, want[i]) {
			t.Errorf("Parts[%d] = %q, want %q", i, got[i], want[i])
		}
	}

	if got, err := Parts(filepath.Join(dir, "missing", "x.opus")); err != nil || len(got) != 0 {
		t.Errorf("missing dir: %v, %v; want none", got, err)
	}
}

func TestCheckFree(t *testing.T) {
	dir := t.TempDir()
	taken := filepath.Join(dir, "taken.opus")
	if err := os.WriteFile(taken, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := CheckFree(taken); !errors.Is(err, ErrExists) {
		t.Errorf("existing: %v, want ErrExists", err)
	}
	if err := CheckFree(filepath.Join(dir, "free.opus")); err != nil {
		t.Errorf("free: %v", err)
	}
}
