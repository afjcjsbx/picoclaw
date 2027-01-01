package mail

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"time"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"

	"github.com/afjcjsbx/picoclaw/pkg/logger"
)

// runWithBackoff keeps an IMAP session alive until ctx ends, reconnecting with
// exponential backoff (1s doubling up to 1m). The backoff restarts from 1s only
// after a session completed a full fetch-and-wait cycle.
func (c *MailChannel) runWithBackoff(ctx context.Context) {
	backoff := initialBackoff
	for ctx.Err() == nil {
		connected, err := c.session(ctx)
		if ctx.Err() != nil {
			return
		}
		if connected {
			backoff = initialBackoff
		}
		logger.WarnCF("mail", "IMAP session ended, reconnecting", map[string]any{
			"error":   fmt.Sprint(err),
			"backoff": backoff.String(),
		})
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = nextBackoff(backoff)
	}
}

// nextBackoff doubles d, capped at maxBackoff.
func nextBackoff(d time.Duration) time.Duration { return min(d*2, maxBackoff) }

// session runs one IMAP connection. connected reports whether the session
// completed at least one full fetch-and-wait cycle before ending.
func (c *MailChannel) session(ctx context.Context) (connected bool, err error) {
	// The channel is a one-slot "something changed" signal fed by EXISTS updates.
	notify := make(chan struct{}, 1)
	cl, err := c.dialIMAP(ctx, notify)
	if err != nil {
		return false, err
	}
	c.setClient(cl)
	defer func() {
		c.setClient(nil)
		_ = cl.Close()
	}()
	// Closing the connection unblocks any in-flight command when the channel
	// context is cancelled (Stop or gateway reload).
	stopWatch := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			_ = cl.Close()
		case <-stopWatch:
		}
	}()
	defer close(stopWatch)

	if err = c.loginIMAP(ctx, cl); err != nil {
		return false, fmt.Errorf("imap login: %w", err)
	}
	sel, err := cl.Select(c.folder(), &imap.SelectOptions{ReadOnly: c.cfg.ObserverMode}).Wait()
	if err != nil {
		return false, fmt.Errorf("imap select %q: %w", c.folder(), err)
	}
	if err = c.initCursor(ctx, cl, sel); err != nil {
		return false, err
	}

	completed := false
	for {
		if err = c.fetchNew(ctx, cl); err != nil {
			return completed, err
		}
		if err = c.waitForMail(ctx, cl, notify); err != nil {
			return completed, err
		}
		completed = true
	}
}

func (c *MailChannel) dialIMAP(ctx context.Context, notify chan<- struct{}) (*imapclient.Client, error) {
	opts := &imapclient.Options{
		Dialer:    &net.Dialer{Timeout: 30 * time.Second},
		TLSConfig: c.tlsConfig(c.cfg.IMAPHost),
		UnilateralDataHandler: &imapclient.UnilateralDataHandler{
			Mailbox: func(data *imapclient.UnilateralDataMailbox) {
				if data.NumMessages == nil {
					return
				}
				select {
				case notify <- struct{}{}:
				default:
				}
			},
		},
	}
	port := c.cfg.IMAPPort
	if port == 0 {
		port = 993
		if c.cfg.IMAPPlaintext {
			port = 143
		}
	}
	addr := net.JoinHostPort(c.cfg.IMAPHost, strconv.Itoa(port))
	conn, err := opts.Dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	if !c.cfg.IMAPPlaintext {
		tlsCfg := c.tlsConfig(c.cfg.IMAPHost)
		if tlsCfg.NextProtos == nil {
			tlsCfg.NextProtos = []string{"imap"}
		}
		tc := tls.Client(conn, tlsCfg)
		if err = tc.HandshakeContext(ctx); err != nil {
			_ = conn.Close()
			return nil, err
		}
		conn = tc
	}
	return imapclient.New(conn, opts), nil
}

func (c *MailChannel) loginIMAP(ctx context.Context, cl *imapclient.Client) error {
	if c.useOAuth {
		token, err := c.tokenSource(ctx)
		if err != nil {
			return fmt.Errorf("oauth token: %w", err)
		}
		return cl.Authenticate(newXOAuth2(c.cfg.Username, token))
	}
	return cl.Login(c.cfg.Username, c.cfg.Password.String()).Wait()
}

// initCursor sets the UID threshold on the first session (or after the server
// reset UIDVALIDITY). Active mode also drains what is still unseen; observer
// mode starts at UIDNEXT so the backlog is never touched.
func (c *MailChannel) initCursor(ctx context.Context, cl *imapclient.Client, sel *imap.SelectData) error {
	if c.cursorSet && c.uidValidity == sel.UIDValidity {
		return nil
	}
	nextUID := sel.UIDNext
	if nextUID == 0 {
		// UIDNEXT is optional on SELECT; derive it so observer mode cannot
		// mistake the whole mailbox for new mail.
		data, err := cl.UIDSearch(&imap.SearchCriteria{}, nil).Wait()
		if err != nil {
			return fmt.Errorf("imap uid search: %w", err)
		}
		nextUID = 1
		for _, uid := range data.AllUIDs() {
			nextUID = max(nextUID, uid+1)
		}
	}
	if c.cfg.ObserverMode {
		c.cursorSet = true
		c.uidValidity = sel.UIDValidity
		c.nextUID = nextUID
		return nil
	}

	data, err := cl.UIDSearch(&imap.SearchCriteria{NotFlag: []imap.Flag{imap.FlagSeen}}, nil).Wait()
	if err != nil {
		return fmt.Errorf("imap search unseen: %w", err)
	}
	// Do not commit the cursor until the unseen drain succeeds: if it fails
	// transiently, the next session must redo the drain instead of starting
	// at UIDNEXT and skipping the unseen mail below it.
	c.nextUID = nextUID
	if err := c.fetchAndDispatch(ctx, cl, sortedUIDs(data.AllUIDs(), 0)); err != nil {
		return err
	}
	c.cursorSet = true
	c.uidValidity = sel.UIDValidity
	return nil
}

// fetchNew fetches every message with UID >= the threshold and advances it.
func (c *MailChannel) fetchNew(ctx context.Context, cl *imapclient.Client) error {
	var set imap.UIDSet
	set.AddRange(c.nextUID, 0) // nextUID:*
	data, err := cl.UIDSearch(&imap.SearchCriteria{UID: []imap.UIDSet{set}}, nil).Wait()
	if err != nil {
		return fmt.Errorf("imap uid search: %w", err)
	}
	// "n:*" always matches the last message, even when its UID is below n.
	return c.fetchAndDispatch(ctx, cl, sortedUIDs(data.AllUIDs(), c.nextUID))
}

// fetchAndDispatch downloads uids in batches of maxFetchBatch. It always uses
// BODY.PEEK[]; active mode marks \Seen only after a message is dispatched and
// observer mode never writes a flag.
func (c *MailChannel) fetchAndDispatch(ctx context.Context, cl *imapclient.Client, uids []imap.UID) error {
	section := &imap.FetchItemBodySection{Peek: true}
	sizeOpts := &imap.FetchOptions{UID: true, RFC822Size: true}
	bodyOpts := &imap.FetchOptions{UID: true, BodySection: []*imap.FetchItemBodySection{section}}

	for start := 0; start < len(uids); start += maxFetchBatch {
		batch := uids[start:min(start+maxFetchBatch, len(uids))]
		// Check RFC822.SIZE before downloading bodies so a giant message cannot
		// exhaust memory on a small device; oversized mail is skipped.
		sizes, err := cl.Fetch(imap.UIDSetNum(batch...), sizeOpts).Collect()
		if err != nil {
			return fmt.Errorf("imap fetch sizes: %w", err)
		}
		sort.Slice(sizes, func(i, j int) bool { return sizes[i].UID < sizes[j].UID })
		var wanted []imap.UID
		for _, m := range sizes {
			if c.maxMessage > 0 && m.RFC822Size > int64(c.maxMessage) {
				logger.WarnCF("mail", "Skipping mail over max_message_bytes", map[string]any{
					"uid": m.UID, "size": m.RFC822Size, "limit": c.maxMessage,
				})
				continue
			}
			wanted = append(wanted, m.UID)
		}
		bodies := make(map[imap.UID][]byte, len(wanted))
		if len(wanted) > 0 {
			msgs, err := cl.Fetch(imap.UIDSetNum(wanted...), bodyOpts).Collect()
			if err != nil {
				return fmt.Errorf("imap fetch: %w", err)
			}
			for _, m := range msgs {
				if raw := m.FindBodySection(section); raw != nil {
					bodies[m.UID] = raw
				}
			}
		}

		for _, m := range sizes {
			if err := ctx.Err(); err != nil {
				return err
			}
			if c.maxMessage > 0 && m.RFC822Size > int64(c.maxMessage) {
				c.nextUID = max(c.nextUID, m.UID+1)
				continue
			}
			raw := bodies[m.UID]
			if raw == nil {
				c.nextUID = max(c.nextUID, m.UID+1)
				continue
			}
			pm, err := parseMail(raw, c.maxAttach, c.maxMessage)
			if err != nil {
				logger.WarnCF("mail", "Skipping unparsable mail", map[string]any{"uid": m.UID, "error": err.Error()})
				c.nextUID = max(c.nextUID, m.UID+1)
				continue
			}
			if err := c.dispatch(ctx, pm, m.UID); err != nil {
				return err
			}
			if !c.cfg.ObserverMode {
				if err := cl.Store(
					imap.UIDSetNum(m.UID),
					&imap.StoreFlags{
						Op: imap.StoreFlagsAdd, Silent: true, Flags: []imap.Flag{imap.FlagSeen},
					},
					nil,
				).Close(); err != nil {
					return fmt.Errorf("imap mark seen: %w", err)
				}
			}
			c.nextUID = max(c.nextUID, m.UID+1)
		}
		// A batch can be shorter than asked for when messages were expunged.
		c.nextUID = max(c.nextUID, batch[len(batch)-1]+1)
	}
	return nil
}

// waitForMail blocks until new mail may have arrived: an IDLE notification when
// the server supports IDLE (renewed every idleTimeout), otherwise the poll interval.
func (c *MailChannel) waitForMail(ctx context.Context, cl *imapclient.Client, notify <-chan struct{}) error {
	if !cl.Caps().Has(imap.CapIdle) {
		return c.pollMail(ctx, cl)
	}

	// go-imap also re-issues IDLE by itself every 28 minutes, so the effective
	// renewal period is min(28m, idle_timeout); this loop adds a catch-up fetch
	// each time round.
	idle, err := cl.Idle()
	if err != nil {
		logger.WarnCF("mail", "IMAP IDLE failed, falling back to polling", map[string]any{
			"error": err.Error(),
		})
		return c.pollMail(ctx, cl)
	}
	timer := time.NewTimer(c.idleTimeout)
	defer timer.Stop()

	var cause error
	select {
	case <-ctx.Done():
		cause = ctx.Err()
	case <-cl.Closed():
		cause = errors.New("imap connection closed")
	case <-notify:
	case <-timer.C:
	}
	if err := idle.Close(); err != nil && cause == nil {
		cause = fmt.Errorf("imap idle close: %w", err)
	}
	if err := idle.Wait(); err != nil && cause == nil {
		cause = fmt.Errorf("imap idle: %w", err)
	}
	if cause != nil {
		if ctx.Err() != nil {
			return cause
		}
		logger.WarnCF("mail", "IMAP IDLE ended with error, falling back to polling", map[string]any{
			"error": cause.Error(),
		})
		return c.pollMail(ctx, cl)
	}
	return nil
}

// pollMail waits one poll interval and runs NOOP, which both reports new mail
// and detects a dead connection.
func (c *MailChannel) pollMail(ctx context.Context, cl *imapclient.Client) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-cl.Closed():
		return errors.New("imap connection closed")
	case <-time.After(c.pollInterval):
	}
	return cl.Noop().Wait()
}

// sortedUIDs returns uids >= from in ascending order.
func sortedUIDs(uids []imap.UID, from imap.UID) []imap.UID {
	out := make([]imap.UID, 0, len(uids))
	for _, uid := range uids {
		if uid >= from {
			out = append(out, uid)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}
