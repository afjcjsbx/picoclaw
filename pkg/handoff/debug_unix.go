//go:build !windows

package handoff

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"
)

// pipeChannel carries CDP over a private pipe pair that the browser inherits as
// fds 3 and 4 (--remote-debugging-pipe). Nothing listens on the network, so no
// other local process (for example a prompt-injected agent with exec access)
// can attach to the browser the user types credentials into. The browser also
// exits by itself when the pipe closes, including when this process dies.
type pipeChannel struct {
	childRead, childWrite   *os.File // fd 3 (commands in), fd 4 (responses out)
	parentRead, parentWrite *os.File
}

func newDebugChannel(string) (debugChannel, error) {
	childRead, parentWrite, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("create isolated browser pipe: %w", err)
	}
	parentRead, childWrite, err := os.Pipe()
	if err != nil {
		_ = childRead.Close()
		_ = parentWrite.Close()
		return nil, fmt.Errorf("create isolated browser pipe: %w", err)
	}
	return &pipeChannel{
		childRead: childRead, childWrite: childWrite,
		parentRead: parentRead, parentWrite: parentWrite,
	}, nil
}

func (p *pipeChannel) flags() []string { return []string{"--remote-debugging-pipe"} }

func (p *pipeChannel) extraFiles() []*os.File { return []*os.File{p.childRead, p.childWrite} }

// started drops the parent's copies of the browser's pipe ends so that the
// browser dying surfaces as EOF on parentRead.
func (p *pipeChannel) started() {
	_ = p.childRead.Close()
	_ = p.childWrite.Close()
}

func (p *pipeChannel) abort() {
	p.started()
	_ = p.parentRead.Close()
	_ = p.parentWrite.Close()
}

func (p *pipeChannel) connect(ctx context.Context, _ <-chan struct{}) (*cdpClient, error) {
	c := newCDPClient(&pipeTransport{
		reader: bufio.NewReaderSize(p.parentRead, 64<<10),
		read:   p.parentRead,
		write:  p.parentWrite,
	})
	if err := attachFirstPage(ctx, c); err != nil {
		c.Close()
		return nil, err
	}
	return c, nil
}

// attachFirstPage attaches the browser-level connection to the initial page.
// Later commands carry the returned session id.
func attachFirstPage(ctx context.Context, c *cdpClient) error {
	timer := time.NewTimer(browserReadyTimeout)
	defer timer.Stop()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		var targets struct {
			TargetInfos []struct {
				TargetID string `json:"targetId"`
				Type     string `json:"type"`
			} `json:"targetInfos"`
		}
		if err := c.Call(ctx, "Target.getTargets", nil, &targets); err != nil {
			return fmt.Errorf("isolated browser did not expose CDP: %w", err)
		}
		for _, target := range targets.TargetInfos {
			if target.Type != "page" {
				continue
			}
			var attached struct {
				SessionID string `json:"sessionId"`
			}
			if err := c.Call(ctx, "Target.attachToTarget", map[string]any{
				"targetId": target.TargetID,
				"flatten":  true,
			}, &attached); err != nil {
				return err
			}
			c.setSession(attached.SessionID)
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return errors.New("isolated browser has no page target")
		case <-ticker.C:
		}
	}
}

// pipeTransport frames CDP messages as NUL-terminated JSON, as the browser
// expects on --remote-debugging-pipe.
type pipeTransport struct {
	reader *bufio.Reader
	read   *os.File

	writeMu sync.Mutex
	write   *os.File
}

func (t *pipeTransport) ReadMessage() ([]byte, error) {
	var msg []byte
	for {
		chunk, err := t.reader.ReadSlice(0)
		msg = append(msg, chunk...)
		if len(msg) > cdpReadLimitBytes {
			return nil, errors.New("CDP message too large")
		}
		switch {
		case err == nil:
			return msg[:len(msg)-1], nil
		case !errors.Is(err, bufio.ErrBufferFull):
			return nil, err
		}
	}
}

func (t *pipeTransport) WriteMessage(data []byte) error {
	t.writeMu.Lock()
	defer t.writeMu.Unlock()
	_ = t.write.SetWriteDeadline(time.Now().Add(cdpCallTimeout))
	_, err := t.write.Write(append(data, 0))
	_ = t.write.SetWriteDeadline(time.Time{})
	return err
}

func (t *pipeTransport) Close() error {
	_ = t.write.Close()
	return t.read.Close()
}
