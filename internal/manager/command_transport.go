package manager

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// childExitWait is how long Close waits for a command server's process after
// each step that ends it, the SDK's CommandTransport default.
const childExitWait = 5 * time.Second

// commandTransport connects to a command server's process as the SDK's
// mcp.CommandTransport does, over pipes it makes itself, so that it reads
// the process's stdout through an answerReader. That transport takes the
// stdout pipe itself and offers no way to wrap it. tripped, when set, runs
// once when a line passes maxAnswerBytes.
type commandTransport struct {
	cmd     *exec.Cmd
	tripped func()
}

// Connect starts the process and connects to it. The session ends the
// process through its stdin, so the session never closes stdout. A line
// over the cap closes it, so a process still writing that line gets a
// broken pipe at once rather than block on the full pipe until Close sends
// SIGTERM.
func (t *commandTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	stdout, err := t.cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	stdin, err := t.cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := t.cmd.Start(); err != nil {
		return nil, err
	}
	// MCP's stdio transport forbids a raw newline inside a message, so one
	// line is one message, and the reader caps a line. The reader books nothing on a call's charge,
	// because one reader serves every call of the process and cannot tell
	// whose answer a line is. Manager.Do books each answer whole.
	out := io.NopCloser(&answerReader{r: stdout, split: splitLine, tripped: func() {
		_ = stdout.Close()
		if t.tripped != nil {
			t.tripped()
		}
	}})
	// A process that breaks one JSON value into several lines passes the reader,
	// so the SDK's own limit bounds the whole value. It counts the newline as
	// well, so it stands two bytes above the reader's, whose error names the cap.
	return (&mcp.IOTransport{Reader: out, Writer: &childStdin{WriteCloser: stdin, cmd: t.cmd}, MaxLineLength: maxAnswerBytes + 2}).Connect(ctx)
}

// childStdin is a process's stdin, whose Close ends the process in the order
// of the SDK's CommandTransport: it closes stdin, then sends SIGTERM, then
// SIGKILL, and after each step waits up to childExitWait for the process to
// exit and reaps it.
type childStdin struct {
	io.WriteCloser
	cmd *exec.Cmd
}

func (c *childStdin) Close() error {
	if err := c.WriteCloser.Close(); err != nil {
		return fmt.Errorf("closing stdin: %v", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- c.cmd.Wait() }()
	wait := func() (bool, error) {
		select {
		case err := <-exited:
			return true, err
		case <-time.After(childExitWait):
			return false, nil
		}
	}
	if done, err := wait(); done {
		return err
	}
	// A failed SIGTERM moves on to SIGKILL at once.
	if c.cmd.Process.Signal(syscall.SIGTERM) == nil {
		if done, err := wait(); done {
			return err
		}
	}
	if err := c.cmd.Process.Kill(); err != nil {
		return err
	}
	if done, err := wait(); done {
		return err
	}
	return errors.New("unresponsive subprocess")
}
