package client

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"split-gh/internal/wire"
)

func releaseServe(t *testing.T) *fakeServe {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
	t.Setenv("GH_REPO", "owner/project")
	f := newFakeServe(t)
	f.reply = func(w http.ResponseWriter, q wire.Request) {
		switch strings.Join(q.Argv, " ") {
		case "release view --json=assets v1":
			wire.Frame(w, 'o', []byte(`{"assets":[{"name":"manifest.txt"},{"name":"manifest.sig"},{"name":"other"}]}`))
		case "release view --json=assets bad":
			wire.Frame(w, 'o', []byte(`{"assets":[{"name":"../escape"}]}`))
		case "release download v1 --pattern=manifest.txt --output=-",
			"release download v1 --pattern=manifest.sig --output=-",
			"release download --pattern=manifest.txt --output=-",
			"release download v1 --repo=owner/project --pattern=*.txt --output=-":
			wire.Frame(w, 'o', []byte("new\x00\xff"))
		case "release download v1 --pattern=failed --output=-":
			wire.Frame(w, 'o', []byte("partial"))
			wire.Frame(w, 'x', []byte{7})
			return
		case "release download v1 --pattern=broken --output=-":
			wire.Frame(w, 'o', []byte("partial"))
			return
		default:
			t.Errorf("unexpected request: %+v", q)
		}
		wire.Frame(w, 'x', []byte{0})
	}
	return f
}

func TestReleaseDownloadDirect(t *testing.T) {
	f := releaseServe(t)
	t.Setenv("GH_REPO", "other/repo")
	dest := filepath.Join(t.TempDir(), "out")
	if code := Main([]string{"-Rowner/project", "release", "download", "v1", "-p*.txt", "-O", dest}); code != 0 {
		t.Fatal(code)
	}
	if got, err := os.ReadFile(dest); err != nil || string(got) != "new\x00\xff" {
		t.Fatalf("%q %v", got, err)
	}
	if got := f.last(t); got.Repo != "owner/project" || len(f.requests) != 1 {
		t.Fatalf("%+v", f.requests)
	}
}

func TestReleaseDownloadFiles(t *testing.T) {
	f := releaseServe(t)
	dir := t.TempDir()
	args := []string{"release", "download", "v1", "-p", "*.txt", "--pattern=*.sig", "-D" + dir}
	if code := Main(args); code != 0 {
		t.Fatal(code)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Fatalf("files: %v", entries)
	}
	for _, name := range []string{"manifest.txt", "manifest.sig"} {
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != "new\x00\xff" {
			t.Fatalf("%s: %q %v", name, got, err)
		}
	}
	if code := Main([]string{"release", "download", "bad", "-D", dir}); code == 0 {
		t.Fatal("accepted unsafe name")
	}
	if code := Main([]string{"release", "download", "v1", "-p", "*.zip", "-D", dir}); code == 0 {
		t.Fatal("accepted no matches")
	}
	dest := filepath.Join(dir, "manifest.txt")
	if err := os.WriteFile(dest, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	base := []string{"release", "download", "-pmanifest.txt", "--dir=" + dir}
	before := len(f.requests)
	for _, flag := range []string{"--skip-existing", "--clobber=false", "--clobber=bad"} {
		if code := Main(append(base, flag)); (code == 0) != (flag == "--skip-existing") {
			t.Errorf("%s: exit %d", flag, code)
		}
	}
	if len(f.requests) != before {
		t.Error("downloaded existing file")
	}
	for _, pattern := range []string{"failed", "broken"} {
		code := Main([]string{"release", "download", "v1", "-p", pattern, "-O", dest, "--clobber"})
		if code == 0 || pattern == "failed" && code != 7 {
			t.Errorf("%s: exit %d", pattern, code)
		}
		if got, _ := os.ReadFile(dest); string(got) != "old" {
			t.Fatalf("%s replaced destination", pattern)
		}
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 2 {
		t.Fatalf("temporary files left: %v", entries)
	}
	old := syscall.Umask(077)
	defer syscall.Umask(old)
	if code := Main(append(base, "--clobber")); code != 0 {
		t.Fatal(code)
	}
	if info, err := os.Stat(dest); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("mode: %v %v", info, err)
	}
	if got, _ := os.ReadFile(dest); string(got) != "new\x00\xff" {
		t.Fatal("clobber failed")
	}
}

func TestReleaseDownloadStdout(t *testing.T) {
	releaseServe(t)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	old := os.Stdout
	os.Stdout = w
	code := Main([]string{"release", "download", "v1", "-p", "manifest.txt", "-O-"})
	os.Stdout = old
	w.Close()
	got, err := io.ReadAll(r)
	if code != 0 || err != nil || string(got) != "new\x00\xff" {
		t.Fatalf("exit %d: %q %v", code, got, err)
	}
}
