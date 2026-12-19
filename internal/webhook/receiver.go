package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"time"
)

const (
	maxBodyBytes  = 25 << 20
	maxNoticeLine = 4096
	socketTimeout = 3 * time.Second
)

type Receiver struct {
	Secrets map[int64][]byte
	Socket  string
	MaxBody int64
	Log     *slog.Logger
}

func (Receiver) String() string   { return "[redacted]" }
func (Receiver) GoString() string { return "[redacted]" }
func (Receiver) Format(state fmt.State, _ rune) {
	_, _ = io.WriteString(state, "[redacted]")
}

func (h Receiver) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/github/webhook" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	appID, err := strconv.ParseInt(r.Header.Get("X-GitHub-Hook-Installation-Target-ID"), 10, 64)
	secret := h.Secrets[appID]
	if err != nil || appID <= 0 || len(secret) == 0 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	maxBody := h.MaxBody
	if maxBody <= 0 || maxBody > maxBodyBytes {
		maxBody = maxBodyBytes
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "webhook body too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "could not read webhook body", http.StatusBadRequest)
		}
		return
	}
	if VerifySignature(secret, body, r.Header.Get("X-Hub-Signature-256")) != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	n, err := ParseNotice(appID, r.Header.Get("X-GitHub-Event"), r.Header.Get("X-GitHub-Delivery"), body)
	if err != nil || n.Validate() != nil {
		http.Error(w, "invalid webhook notice", http.StatusBadRequest)
		return
	}
	if n.Event == "ping" {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	line, err := json.Marshal(n)
	if err != nil || len(line)+1 > maxNoticeLine {
		http.Error(w, "invalid webhook notice", http.StatusBadRequest)
		return
	}
	if err := h.forward(r.Context(), append(line, '\n')); err != nil {
		if h.Log != nil {
			h.Log.Warn("webhook forwarding failed", "delivery_id", n.DeliveryID)
		}
		http.Error(w, "webhook delivery unavailable", http.StatusBadGateway)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (h Receiver) forward(ctx context.Context, line []byte) error {
	ctx, cancel := context.WithTimeout(ctx, socketTimeout)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "unix", h.Socket)
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	if err := conn.SetWriteDeadline(deadline); err != nil {
		return err
	}
	_, err = conn.Write(line)
	return err
}
