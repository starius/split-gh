package client

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"split-gh/internal/wire"
)

type downloadArgs struct {
	repo, tag, output, dir string
	patterns               []string
	clobber, skipExisting  bool
}

// Keep local paths and overwrite flags out of the request and audit log.
func parseDownload(args []string) (*downloadArgs, error) {
	d := &downloadArgs{}
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !strings.HasPrefix(a, "-") {
			if d.tag != "" || a == "" {
				return nil, errors.New("expected a single release tag")
			}
			d.tag = a
			continue
		}
		name, value, has := strings.Cut(a, "=")
		if len(name) > 2 && !strings.HasPrefix(name, "--") {
			name, value, has = a[:2], a[2:], true
		}
		switch name {
		case "--clobber", "--skip-existing":
			on := true
			if has {
				var err error
				if on, err = strconv.ParseBool(value); err != nil {
					return nil, fmt.Errorf("invalid value for %s", name)
				}
			}
			if name == "--clobber" {
				d.clobber = on
			} else {
				d.skipExisting = on
			}
			continue
		case "-R", "--repo", "-p", "--pattern", "-O", "--output", "-D", "--dir":
		default:
			return nil, fmt.Errorf("unsupported release download flag %q", name)
		}
		if !has {
			i++
			if i >= len(args) {
				return nil, fmt.Errorf("%s needs a value", name)
			}
			value = args[i]
		}
		if value == "" {
			return nil, fmt.Errorf("%s needs a value", name)
		}
		switch name {
		case "-R", "--repo":
			d.repo = value
		case "-p", "--pattern":
			d.patterns = append(d.patterns, value)
		case "-O", "--output":
			d.output = value
		case "-D", "--dir":
			d.dir = value
		}
	}
	if d.tag == "" && len(d.patterns) == 0 {
		return nil, errors.New("specify a tag or a pattern for the latest release")
	}
	if d.clobber && d.skipExisting {
		return nil, errors.New("specify only one of --clobber or --skip-existing")
	}
	return d, nil
}

func (d *downloadArgs) argv(patterns []string) []string {
	args := []string{"release", "download"}
	if d.tag != "" {
		args = append(args, d.tag)
	}
	if d.repo != "" {
		args = append(args, "--repo="+d.repo)
	}
	for _, p := range patterns {
		args = append(args, "--pattern="+p)
	}
	return append(args, "--output=-")
}

func (d *downloadArgs) run(q wire.Request) int {
	get := func(out io.Writer) int { return ask(q, out) }
	if d.output == "-" {
		return get(os.Stdout)
	}
	if d.output != "" {
		return d.saveAsset(d.output, get)
	}
	if len(d.patterns) == 1 && !strings.ContainsAny(d.patterns[0], "*?[\\") {
		return d.saveNamed(d.patterns[0], get)
	}

	// Only multi-file or wildcard requests need the list of local filenames.
	// Each transfer still runs the real gh release download with stdout only.
	view := q
	view.Argv = []string{"release", "view", "--json=assets"}
	if d.tag != "" {
		view.Argv = append(view.Argv, d.tag)
	}
	var listing bytes.Buffer
	if code := ask(view, &listing); code != 0 {
		return code
	}
	var release struct{ Assets []struct{ Name string } }
	if err := json.Unmarshal(listing.Bytes(), &release); err != nil {
		fmt.Fprintln(os.Stderr, "gh: can't read release assets:", err)
		return 1
	}
	matched := false
	for _, a := range release.Assets {
		if !matches(d.patterns, a.Name) {
			continue
		}
		matched = true
		// Quote glob metacharacters in an asset name for gh's pattern flag.
		pattern := strings.NewReplacer("*", "\\*", "?", "\\?", "[", "\\[").Replace(a.Name)
		q.Argv = d.argv([]string{pattern})
		if code := d.saveNamed(a.Name, get); code != 0 {
			return code
		}
	}
	if !matched {
		fmt.Fprintln(os.Stderr, "gh: no assets match the file pattern")
		return 1
	}
	return 0
}

func (d *downloadArgs) saveNamed(name string, get func(io.Writer) int) int {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
		fmt.Fprintf(os.Stderr, "gh: unexpected asset name %q\n", name)
		return 1
	}
	return d.saveAsset(filepath.Join(d.dir, name), get)
}

// matches follows gh: no pattern selects every asset.
func matches(patterns []string, name string) bool {
	if len(patterns) == 0 {
		return true
	}
	for _, p := range patterns {
		if ok, _ := filepath.Match(p, name); ok {
			return true
		}
	}
	return false
}

// saveAsset writes to a temporary file beside dest and moves it there only
// after the whole asset arrived, so a failed download leaves no partial file.
// Without --clobber, a hard link publishes it, which never replaces a file
// that appeared meanwhile. The umask applies as for gh.
func (d *downloadArgs) saveAsset(dest string, get func(io.Writer) int) int {
	fail := func(err error) int {
		fmt.Fprintln(os.Stderr, "gh:", err)
		return 1
	}
	exists := func() int {
		if d.skipExisting {
			return 0
		}
		fmt.Fprintf(os.Stderr, "gh: %s already exists (use `--clobber` to overwrite file or `--skip-existing` to skip file)\n", dest)
		return 1
	}
	if _, err := os.Lstat(dest); err == nil && !d.clobber {
		return exists()
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
		return fail(err)
	}
	tmp, err := createTemp(filepath.Dir(dest), "."+filepath.Base(dest))
	if err != nil {
		return fail(err)
	}
	defer os.Remove(tmp.Name())
	// Deferred calls don't run when a signal ends the process.
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	stop := make(chan struct{})
	defer func() { signal.Stop(signals); close(stop) }()
	go func() {
		select {
		case <-signals:
			os.Remove(tmp.Name())
			os.Exit(130)
		case <-stop:
		}
	}()
	code := get(tmp)
	if err := tmp.Close(); err != nil && code == 0 {
		return fail(err)
	}
	if code != 0 {
		return code
	}
	if d.clobber {
		if err := os.Rename(tmp.Name(), dest); err != nil {
			return fail(err)
		}
		return 0
	}
	if err := os.Link(tmp.Name(), dest); errors.Is(err, fs.ErrExist) {
		return exists()
	} else if err != nil {
		return fail(err)
	}
	return 0
}

// createTemp is os.CreateTemp with mode 0666, so the umask decides.
func createTemp(dir, prefix string) (*os.File, error) {
	for i := 0; ; i++ {
		name := filepath.Join(dir, prefix+"."+strconv.FormatUint(rand.Uint64(), 36))
		f, err := os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0666)
		if !errors.Is(err, fs.ErrExist) || i >= 100 {
			return f, err
		}
	}
}
