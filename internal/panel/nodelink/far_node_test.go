package nodelink_test

import (
	"context"
	"errors"
	"net"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/protobuf/proto"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/panel/nodelink"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/httpserver"
	"github.com/halvo/halvo/internal/shared/ids"
)

// carry moves what it reads from one connection to the other after a delay of
// the bubble's clock, as a long line does. The line itself has no limit.
func carry(from, to net.Conn, delay time.Duration) {
	type part struct {
		data []byte
		due  time.Time
	}
	line := make(chan part, 1<<12)
	go func() {
		defer func() { _ = to.Close() }()
		for p := range line {
			<-time.After(time.Until(p.due))
			if _, err := to.Write(p.data); err != nil {
				_ = from.Close()
			}
		}
	}()
	defer close(line)
	for {
		b := make([]byte, 32<<10)
		n, err := from.Read(b)
		if n > 0 {
			line <- part{b[:n], time.Now().Add(delay)}
		}
		if err != nil {
			return
		}
	}
}

// The largest messages of a node that is 300 ms away reach the panel long
// before a timeout, although the panel takes only a part of each before it
// reads it: its Hello, and a message of the stream with a report behind it.
//
// Task: TASK-0752 AC-03 (S-07, S-08)
func TestLargestMessagesOfAFarNode(t *testing.T) {
	const away, most = 300 * time.Millisecond, httpserver.DefaultDeadline / 5
	p := paneltest.New(t, paneltest.Options{})
	d := p.EnrollNode("far")
	d.MustHello(t)
	server, _ := p.CreateServer(p.Login(p.CreateUser("admin", true)), d.NodeID, "")

	synctest.Test(t, func(t *testing.T) {
		ln := newPipeListener()
		srv, err := httpserver.New(httpserver.Config{
			Handler: p.App.Handler, Dev: true, Logger: p.Logs.Logger(),
			RequestBuffer: httpserver.PanelRequestBuffer, ConnectionBuffer: httpserver.PanelConnectionBuffer,
		})
		if err != nil {
			t.Fatal(err)
		}
		served := make(chan error, 1)
		go func() { served <- srv.Serve(ln) }()
		h2 := new(http.Protocols)
		h2.SetUnencryptedHTTP2(true)
		tr := &http.Transport{Protocols: h2, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			panel, err := ln.dial(ctx, network, address)
			if err != nil {
				return nil, err
			}
			node, line := net.Pipe()
			go carry(line, panel, away/2)
			go carry(panel, line, away/2)
			return node, nil
		}}
		p.H2C, p.URL = &http.Client{Transport: tr}, "http://127.0.0.1:1"
		defer func() {
			tr.CloseIdleConnections()
			_ = srv.Close()
			if err := <-served; !errors.Is(err, http.ErrServerClosed) {
				t.Errorf("serve: %v", err)
			}
			synctest.Sleep(time.Minute) // what is under way arrives
		}()

		hello := &daemonv1.HelloRequest{SupportsPanelOrigins: true, Version: "test", ContractVersion: paneltest.ContractVersion, EnrollmentEpoch: d.Epoch, System: paneltest.System()}
		// As many commands as a Hello may have, with the starts that fill it.
		for range nodelink.MaxHelloCommands {
			result := paneltest.ResultMsg(ids.New(ids.Command), "")
			result.Start = &daemonv1.StartOutcome{EffectiveArgv: []string{strings.Repeat("x", 950)}}
			hello.Commands = append(hello.Commands, &daemonv1.CommandStatus{CommandId: result.GetCommandId(), Result: result})
		}
		if size := proto.Size(hello); size < httpserver.StreamMessageLimit*9/10 || size > httpserver.StreamMessageLimit {
			t.Fatalf("the Hello has %d bytes", size)
		}
		start := time.Now()
		if _, err := d.Client().Hello(t.Context(), hello); err != nil {
			t.Fatal(err)
		}
		took := time.Since(start)
		t.Logf("a Hello of %d KiB: %v", proto.Size(hello)>>10, took)
		if took < away || took > most {
			t.Errorf("a Hello of %d KiB took %v", proto.Size(hello)>>10, took)
		}

		ctx, cancel := context.WithTimeout(t.Context(), httpserver.DefaultDeadline)
		defer cancel()
		stream, err := d.Client().Connect(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = stream.Close() }()
		start = time.Now()
		if err := stream.Send(paneltest.Accepted(strings.Repeat("x", httpserver.StreamMessageLimit-64), p.Clock.Now())); err != nil {
			t.Fatal(err)
		}
		if err := stream.Send(paneltest.Event(d.Epoch, 1, server, starting)); err != nil {
			t.Fatal(err)
		}
		for {
			m, err := stream.Receive()
			if err != nil {
				t.Fatalf("after %v: %v", time.Since(start), err)
			}
			if m.GetEventAck() != nil {
				break
			}
		}
		took = time.Since(start)
		t.Logf("a message of 1 MiB and the answer to the report behind it: %v", took)
		if took < away || took > most {
			t.Errorf("a message of 1 MiB took %v", took)
		}
	})
}
