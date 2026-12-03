package runtime

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
)

const privateOutputLimit = 64 << 10

var errPrivateOutputLimit = errors.New("apple/container diagnostic exceeded 64 KiB")

// Queries can return unrelated runtime paths or config. Bound stdout while the
// CLI runs, discard stderr and let callers decode only the fields they need.
func (c *Client) readPrivateJSON(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.Bin, args...)
	cmd.WaitDelay = pipeWaitDelay
	out := &limitedCommandOutput{remaining: privateOutputLimit, cancel: cancel}
	cmd.Stdout, cmd.Stderr = out, io.Discard
	err := cmd.Run()
	if out.overflow {
		return nil, errPrivateOutputLimit
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		return nil, errors.New("apple/container diagnostic failed")
	}
	return out.buffer.Bytes(), nil
}

type limitedCommandOutput struct {
	// Do not embed bytes.Buffer: its promoted ReadFrom would let io.Copy
	// bypass Write, defeating these limits when os/exec drains the pipes.
	buffer    bytes.Buffer
	remaining int
	overflow  bool
	cancel    context.CancelFunc
}

func (b *limitedCommandOutput) Write(p []byte) (int, error) {
	if len(p) > b.remaining {
		n, _ := b.buffer.Write(p[:b.remaining])
		b.remaining = 0
		b.overflow = true
		if b.cancel != nil {
			b.cancel()
		}
		return n, io.ErrShortBuffer
	}
	b.remaining -= len(p)
	return b.buffer.Write(p)
}
