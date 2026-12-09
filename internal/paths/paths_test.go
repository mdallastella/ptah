package paths

import (
	"errors"
	"os"
	"path/filepath"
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
	got, err := r.Output("", false)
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
		got, err := r.Output(tt.arg, false)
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
	if _, err := r.Output("call.opus", false); !errors.Is(err, ErrExists) {
		t.Errorf("without force: got %v, want ErrExists", err)
	}
	got, err := r.Output("call.opus", true)
	if err != nil || got != existing {
		t.Errorf("with force: got %q, %v; want %q, nil", got, err, existing)
	}
}

func TestDefaultName(t *testing.T) {
	if got, want := DefaultName(fixedNow), "ptah-20261209-161805.opus"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}
