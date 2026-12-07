package nodelink_test

import (
	"bytes"
	"context"
	"testing"

	"connectrpc.com/connect/v2"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// SPEC-0011 D40 (TASK-0105): Hello stores the node's data-path pin, the
// latest value replaces the previous one, an empty one clears it, any other
// length is invalid_argument and changes nothing.
func TestHelloDataPathPin(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("pin")
	pin := func() []byte {
		got, err := p.App.Infra.DataTLSSPKI(context.Background(), nil, d.NodeID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	a, b := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	d.SPKI = a
	d.MustHello(t)
	if !bytes.Equal(pin(), a) {
		t.Fatal("pin not stored")
	}
	d.SPKI = b
	d.MustHello(t)
	if !bytes.Equal(pin(), b) {
		t.Fatal("pin not replaced after a certificate change")
	}
	for _, bad := range [][]byte{{1}, bytes.Repeat([]byte{3}, 31), bytes.Repeat([]byte{3}, 33)} {
		_, err := d.Client().Hello(context.Background(), &daemonv1.HelloRequest{Version: "t", ContractVersion: paneltest.ContractVersion,
			EnrollmentEpoch: d.Epoch, System: paneltest.System(), DataTlsSpkiSha256: bad})
		if connect.CodeOf(err) != connect.CodeInvalidArgument || paneltest.ErrorCode(err) != "validation_failed" {
			t.Fatalf("%d bytes: %v", len(bad), err)
		}
	}
	if !bytes.Equal(pin(), b) {
		t.Fatal("a refused Hello changed the pin")
	}
	d.SPKI = nil
	d.MustHello(t)
	if pin() != nil {
		t.Fatal("an empty pin did not clear it")
	}
}
