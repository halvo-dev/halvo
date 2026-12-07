package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/shared/httpserver"
)

// readProblem reads one response from a raw connection and returns its
// status and problem type.
func readProblem(t *testing.T, conn net.Conn) (int, string) {
	t.Helper()
	res, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	var p struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(b, &p)
	return res.StatusCode, p.Type
}

func contentWrite(h *filesHarness, name string, length int, part string) string {
	return rawRequest(http.MethodPut, "/api/servers/"+h.serverID+"/fs/content?path="+name+"&mode=create",
		map[string]string{"Authorization": "Bearer " + writeToken(h), "Content-Type": "application/octet-stream", "Content-Length": fmt.Sprint(length)}, part)
}

// Parity E3-16 (FT-R3; SPEC-0003 § Error cases): a content write whose
// body stalls past the transfer read deadline answers 504
// file_operation_timeout (never 500), and nothing is published.
func TestStalledContentWriteAnswersFileOperationTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newFilesHarness(t)
		p := h.pipe()
		defer drainBubble()
		conn := p.raw(nil)
		defer func() { _ = conn.Close() }()
		go func() { _, _ = conn.Write([]byte(contentWrite(h, "stalled.bin", 100, "part"))) }()
		start := time.Now()
		status, typ := readProblem(t, conn)
		if status != http.StatusGatewayTimeout || typ != "urn:halvo:problem:"+string(apierrors.FileOperationTimeout) {
			t.Fatalf("stalled body: %d %q", status, typ)
		}
		if waited := time.Since(start); waited < httpserver.TransferReadDeadline {
			t.Fatalf("answered after %v, before the read deadline", waited)
		}
		if _, err := os.Lstat(filepath.Join(h.data, "stalled.bin")); !os.IsNotExist(err) {
			t.Fatalf("stalled upload published: %v", err)
		}
	})
}

// Parity E3-16 (FT-R3): a body shorter than its Content-Length answers 400
// bad_request (never 500), and nothing is published.
func TestShortContentWriteAnswersBadRequest(t *testing.T) {
	h := newFilesHarness(t)
	srv := h.start()
	conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", strings.TrimPrefix(srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Write([]byte(contentWrite(h, "short.bin", 100, "part"))); err != nil {
		t.Fatal(err)
	}
	if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	status, typ := readProblem(t, conn)
	if status != http.StatusBadRequest || typ != "urn:halvo:problem:"+string(apierrors.BadRequest) {
		t.Fatalf("short body: %d %q", status, typ)
	}
	if _, err := os.Lstat(filepath.Join(h.data, "short.bin")); !os.IsNotExist(err) {
		t.Fatalf("short upload published: %v", err)
	}
}

// Parity E3-16 (FT-R3; files_handlers.go fsCode): a file system operation
// that ran into its deadline (the request context or an I/O deadline, also
// wrapped) maps to file_operation_timeout, which the contract answers 504.
func TestFsDeadlineMapsToFileOperationTimeout(t *testing.T) {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	<-ctx.Done()
	for _, err := range []error{
		context.DeadlineExceeded,
		ctx.Err(),
		os.ErrDeadlineExceeded,
		fmt.Errorf("fs: write: %w", context.DeadlineExceeded),
		&os.PathError{Op: "read", Path: "x", Err: os.ErrDeadlineExceeded},
		errors.Join(errors.New("copy"), os.ErrDeadlineExceeded),
	} {
		if code, retry := fsCode(err); code != apierrors.FileOperationTimeout || retry != "" {
			t.Errorf("fsCode(%v) = %s %q", err, code, retry)
		}
	}
	if status, ok := apierrors.FileOperationTimeout.HTTPStatus(); !ok || status != http.StatusGatewayTimeout {
		t.Fatalf("file_operation_timeout status %d %v", status, ok)
	}
	// A canceled request is not a timeout.
	if code, _ := fsCode(context.Canceled); code == apierrors.FileOperationTimeout {
		t.Fatal("context.Canceled mapped to file_operation_timeout")
	}
}
