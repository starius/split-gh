package wire

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
)

const MaxRequest = 64 << 10
const MaxOutput = 16 << 20
const MaxAsset = 2 << 30

// OutputBudget counts stdout and stderr together, except that a release
// download gets a separate allowance for the bytes of one asset.
type OutputBudget struct {
	Download      bool
	output, asset int64
}

// Take charges a frame, reserving space for the server's final error and status.
func (b *OutputBudget) Take(kind byte, n int64, reserve int64) bool {
	if b.Download && kind == 'o' {
		b.asset += n
		return b.asset <= MaxAsset
	}
	b.output += n
	return b.output <= MaxOutput-reserve
}

// DecodeRequest strictly decodes the body of POST /gh: one JSON object with
// known fields only, and version 1.
func DecodeRequest(b []byte) (Request, error) {
	var q Request
	if len(b) > MaxRequest {
		return q, errors.New("request too large")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&q); err != nil {
		return q, err
	}
	var extra any
	if d.Decode(&extra) != io.EOF {
		return q, errors.New("trailing data")
	}
	if q.V != 1 {
		return q, errors.New("unsupported version")
	}
	return q, nil
}

// Frame writes one frame: its kind, its length and the bytes.
func Frame(w io.Writer, k byte, b []byte) error {
	var h [5]byte
	h[0] = k
	binary.BigEndian.PutUint32(h[1:], uint32(len(b)))
	if n, e := w.Write(h[:]); e != nil {
		return e
	} else if n != len(h) {
		return io.ErrShortWrite
	}
	if n, e := w.Write(b); e != nil {
		return e
	} else if n != len(b) {
		return io.ErrShortWrite
	}
	return nil
}

// Receive copies the frames of an answer to out and errout, and returns the
// exit status.
func Receive(r io.Reader, out, errout io.Writer, budget OutputBudget) (int, error) {
	// A frame length is untrusted. Stream even a large frame in bounded chunks.
	buf := make([]byte, 32<<10)
	var h [5]byte
	for {
		if _, err := io.ReadFull(r, h[:]); err != nil {
			return 1, err
		}
		n := int64(binary.BigEndian.Uint32(h[1:]))
		if !budget.Take(h[0], n, 0) {
			return 1, errors.New("response too large")
		}
		switch h[0] {
		case 'o', 'e':
			w := out
			if h[0] == 'e' {
				w = errout
			}
			for n > 0 {
				chunk := buf[:min(n, int64(len(buf)))]
				if _, err := io.ReadFull(r, chunk); err != nil {
					return 1, err
				}
				if written, err := w.Write(chunk); err != nil {
					return 1, err
				} else if written != len(chunk) {
					return 1, io.ErrShortWrite
				}
				n -= int64(len(chunk))
			}
		case 'x':
			if n != 1 {
				return 1, errors.New("invalid exit status")
			}
			if _, err := io.ReadFull(r, buf[:1]); err != nil {
				return 1, err
			}
			return int(buf[0]), nil
		default:
			return 1, errors.New("invalid frame")
		}
	}
}
