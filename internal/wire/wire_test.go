package wire

import (
	"bytes"
	"encoding/binary"
	"io"
	"strings"
	"testing"
)

func TestDecodeRequest(t *testing.T) {
	for _, tc := range []struct {
		s  string
		ok bool
	}{
		{`{"v":1,"repo":"o/r"}` + "\n", true},
		{`{"v":1,"repo":"o/r"}`, true},
		{`{"v":1,"extra":1}`, false},
		{`{"v":2}`, false},
		{`{"v":1} {}`, false},
		{`{"v":1} x`, false},
		{`{"v":1,"argv":["` + strings.Repeat("x", MaxRequest) + `"]}`, false},
	} {
		_, e := DecodeRequest([]byte(tc.s))
		if (e == nil) != tc.ok {
			t.Errorf("%.40q: %v", tc.s, e)
		}
	}
}

func FuzzDecodeRequest(f *testing.F) {
	f.Add([]byte("{\"v\":1}\n"))
	f.Fuzz(func(t *testing.T, b []byte) { _, _ = DecodeRequest(b) })
}

func FuzzReceive(f *testing.F) {
	f.Add([]byte{'x', 0, 0, 0, 1, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		_, _ = Receive(bytes.NewReader(data), io.Discard, io.Discard, OutputBudget{})
	})
}

type shortWriter struct{}

func (shortWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	return len(p) - 1, nil
}

func TestFrames(t *testing.T) {
	var buf, out, errout bytes.Buffer
	for _, f := range []struct {
		kind byte
		data string
	}{{'o', "out"}, {'e', "err"}, {'x', "\x03"}} {
		if err := Frame(&buf, f.kind, []byte(f.data)); err != nil {
			t.Fatal(err)
		}
	}
	if code, err := Receive(&buf, &out, &errout, OutputBudget{}); err != nil || code != 3 || out.String() != "out" || errout.String() != "err" {
		t.Fatalf("code=%d stdout=%q stderr=%q err=%v", code, out.String(), errout.String(), err)
	}
	if err := Frame(shortWriter{}, 'o', []byte("hello")); err != io.ErrShortWrite {
		t.Fatalf("short write: %v", err)
	}
	if _, err := Receive(bytes.NewReader([]byte{'j', 0, 0, 0, 0}), io.Discard, io.Discard, OutputBudget{}); err == nil {
		t.Fatal("unknown frame kind accepted")
	}
}

func TestDownloadBudget(t *testing.T) {
	b := OutputBudget{Download: true}
	if !b.Take('o', MaxAsset-1, 4096) || !b.Take('e', MaxOutput-4096, 4096) || !b.Take('o', 1, 4096) {
		t.Fatal("asset and diagnostics should have separate limits")
	}
	if b.Take('o', 1, 4096) || b.Take('e', 1, 4096) {
		t.Fatal("accepted excess output")
	}
	for _, tc := range []struct {
		kind     byte
		n        uint32
		download bool
	}{
		{'o', MaxOutput + 1, false}, {'e', MaxOutput + 1, true}, {'o', MaxAsset + 1, true},
	} {
		var h [5]byte
		h[0] = tc.kind
		binary.BigEndian.PutUint32(h[1:], tc.n)
		if _, err := Receive(bytes.NewReader(h[:]), io.Discard, io.Discard, OutputBudget{Download: tc.download}); err == nil || err.Error() != "response too large" {
			t.Errorf("%+v: %v", tc, err)
		}
	}
}
