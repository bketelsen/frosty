package webhook

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/bketelsen/frosty/internal/store"
)

type NoticeHandler interface {
	HandleNotice(ctx context.Context, n Notice)
}

type Listener struct {
	Path    string
	Store   *store.Store
	Handler NoticeHandler
	Revoke  func(ctx context.Context, appID int64, deliveryID string) (bool, error)
	Log     *slog.Logger
}

func (l *Listener) Serve(ctx context.Context) error {
	if ctx.Err() != nil {
		return nil
	}
	if err := l.removeStaleSocket(ctx); err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("prepare webhook socket: %w", err)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: l.Path, Net: "unix"})
	if err != nil {
		return fmt.Errorf("listen on webhook socket: %w", err)
	}
	ln.SetUnlinkOnClose(false)
	defer ln.Close()
	socket, err := os.Lstat(l.Path)
	if err != nil {
		return fmt.Errorf("stat webhook socket: %w", err)
	}
	if socket.Mode()&os.ModeSocket == 0 {
		return errors.New("webhook socket path is not a socket")
	}
	defer func() {
		if current, err := os.Lstat(l.Path); err == nil && os.SameFile(socket, current) {
			_ = os.Remove(l.Path)
		}
	}()
	if err := os.Chmod(l.Path, 0660); err != nil {
		return fmt.Errorf("set webhook socket permissions: %w", err)
	}

	return l.serve(ctx, ln)
}

func (l *Listener) serve(ctx context.Context, ln net.Listener) error {
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	var delay time.Duration
	for ctx.Err() == nil {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return nil
			}
			// Keep the service alive on timeouts, descriptor exhaustion, aborted
			// connections, and other accept failures until the listener closes.
			delay = min(max(5*time.Millisecond, delay*2), time.Second)
			if l.Log != nil {
				l.Log.Warn("webhook accept failed, retrying", "error", err, "delay", delay)
			}
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(delay):
				continue
			}
		}
		delay = 0
		n, ok := readNotice(ctx, conn)
		if ok && ctx.Err() == nil {
			l.record(ctx, n)
		}
	}
	return nil
}

func (l *Listener) removeStaleSocket(ctx context.Context) error {
	socket, err := os.Lstat(l.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if socket.Mode()&os.ModeSocket == 0 {
		return errors.New("path exists and is not a socket")
	}
	dialer := net.Dialer{Timeout: socketTimeout}
	conn, err := dialer.DialContext(ctx, "unix", l.Path)
	if err == nil {
		conn.Close()
		return errors.New("path already has an active listener")
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return err
	}
	current, err := os.Lstat(l.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !os.SameFile(socket, current) {
		return errors.New("socket changed during the stale check")
	}
	return os.Remove(l.Path)
}

func readNotice(ctx context.Context, conn net.Conn) (Notice, bool) {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := conn.SetReadDeadline(time.Now().Add(socketTimeout)); err != nil {
		return Notice{}, false
	}
	line, err := bufio.NewReaderSize(conn, maxNoticeLine).ReadSlice('\n')
	if err != nil {
		return Notice{}, false
	}
	var n Notice
	if json.Unmarshal(line, &n) != nil || n.Validate() != nil {
		return Notice{}, false
	}
	n.Repo = strings.ToLower(n.Repo)
	return n, true
}

func (l *Listener) record(ctx context.Context, n Notice) {
	var fresh bool
	var err error
	if n.Event == "github_app_authorization" && n.Action == "revoked" {
		if l.Revoke == nil {
			err = errors.New("authorization revocation handler missing")
		} else {
			fresh, err = l.Revoke(ctx, n.AppID, n.DeliveryID)
		}
	} else {
		event := store.Event{Kind: "github." + n.Event, Subject: n.Repo, Summary: n.summary()}
		fresh, err = l.Store.RecordDeliveryEvent(ctx, n.DeliveryID, n.Event, event)
	}
	if err != nil {
		if l.Log != nil && ctx.Err() == nil {
			l.Log.Error("could not record webhook delivery", "delivery_id", n.DeliveryID)
		}
		return
	}
	if fresh && l.Handler != nil {
		l.Handler.HandleNotice(ctx, n)
	}
}

func (n Notice) summary() string {
	summary := n.Event
	// Store recognized action names without copying arbitrary socket text into the event.
	switch n.Action {
	case "added", "assigned", "closed", "completed", "converted_to_draft", "created",
		"deleted", "dismissed", "edited", "in_progress", "labeled", "locked", "new_permissions_accepted", "opened",
		"pinned", "queued", "ready_for_review", "removed", "renamed", "reopened",
		"requested", "rerequested", "review_request_removed", "review_requested",
		"submitted", "suspend", "synchronize", "transferred", "unassigned", "unlabeled",
		"unlocked", "unpinned", "unsuspend", "waiting":
		summary += " " + n.Action
	}
	if n.Repo != "" {
		summary += " on " + n.Repo
		if n.Number > 0 {
			summary += "#" + strconv.Itoa(n.Number)
		}
	}
	return summary
}
