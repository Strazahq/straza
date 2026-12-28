package server

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"hash"
	"io"

	"github.com/strazahq/straza/internal/filesend"
)

// headBytes is how much of a file its type is read from (spec/file-send
// section 3.3).
const headBytes = 512

// checkedFile reads the bytes of one file as they come and holds them against
// what its object says. It ends with io.EOF only for the file that was
// decided, and with a fault for any other one, so the last bytes of a wrong
// file never look like its end.
type checkedFile struct {
	r     io.Reader
	want  sentFile
	fault func(error) error
	head  []byte // the first bytes, read and not given out yet
	began bool
	sum   hash.Hash
	err   error
}

// newCheckedFile answers the bytes of the part r of the file f. fault answers
// the error for what a read or a check found.
func newCheckedFile(r io.Reader, f sentFile, fault func(error) error) *checkedFile {
	return &checkedFile{r: r, want: f, fault: fault, sum: sha256.New()}
}

func (c *checkedFile) Read(p []byte) (int, error) {
	if !c.began {
		c.began = true
		c.begin()
	}
	if c.err != nil || len(p) == 0 {
		return 0, c.err
	}
	if len(c.head) > 0 {
		n := copy(p, c.head)
		c.head = c.head[n:]
		return n, nil
	}
	n, err := c.r.Read(p)
	c.sum.Write(p[:n])
	switch {
	case err == io.EOF:
		c.err = c.end()
	case err != nil:
		c.err = c.fault(err)
	}
	return n, c.err
}

// begin reads the first bytes and holds the type they show against the
// file's, by the same rule with which the client named it.
func (c *checkedFile) begin() {
	head := make([]byte, min(headBytes, c.want.file.Size))
	if _, err := io.ReadFull(c.r, head); err != nil {
		c.err = c.fault(err)
		return
	}
	c.sum.Write(head)
	if got, ok := filesend.TypeOf(c.want.mark.Types, head); !ok || got != c.want.file.MimeType {
		c.err = c.fault(fmt.Errorf("the first bytes of the file %s do not show the type %s", c.want.file.ID, c.want.file.MimeType))
		return
	}
	c.head = head
}

// end answers io.EOF for a file whose SHA-256 is the one of its object.
func (c *checkedFile) end() error {
	if got := base64.RawURLEncoding.EncodeToString(c.sum.Sum(nil)); got != c.want.file.Digest.Value {
		return c.fault(fmt.Errorf("the SHA-256 of the file %s is another one", c.want.file.ID))
	}
	return io.EOF
}
