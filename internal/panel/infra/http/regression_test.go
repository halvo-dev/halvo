package http_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/halvo/halvo/internal/panel/infra"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// Review finding 2: Enroll and IssueEnrollmentToken follow one lock order
// (node, then tokens), so running them concurrently for one node never
// deadlocks. Before the fix Enroll locked the token first and failed with
// SQLSTATE 40P01 here.
func TestEnrollAndTokenReplacementLockOrder(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	nodeID, tok := p.CreateNode("lockorder")
	enrollReady, issueReady, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var enrollOnce, issueOnce sync.Once
	pool := p.TracedPool(func(sql string) {
		// Enroll holds its first lock when it reaches the token row lock
		// (the node lock with the fixed order); Issue holds the node lock
		// when it invalidates the unused tokens.
		if strings.Contains(sql, "-- name: LockEnrollmentToken ") {
			enrollOnce.Do(func() { close(enrollReady); <-release })
		}
		if strings.Contains(sql, "-- name: InvalidateUnusedTokens ") {
			issueOnce.Do(func() { close(issueReady); <-release })
		}
	})
	svc, err := infra.NewService(pool, p.Clock, p.Logs.Logger(), infra.Config{PanelURL: p.PublicURL, Dev: true})
	if err != nil {
		t.Fatal(err)
	}
	pub, _, _ := ed25519.GenerateKey(rand.Reader)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	enrollDone, issueDone := make(chan error, 1), make(chan error, 1)
	go func() {
		_, err := svc.Enroll(ctx, infra.EnrollInput{Token: tok.Reveal(), PublicKey: pub, System: infra.SystemInfo{MemoryBytes: 8 << 30}})
		enrollDone <- err
	}()
	paneltest.Wait(t, enrollReady)
	go func() { _, err := svc.IssueEnrollmentToken(ctx, nodeID); issueDone <- err }()
	p.WaitReadyOrBlocked(t, issueReady)
	close(release)
	if err := paneltest.Outcome(t, enrollDone); err != nil {
		t.Errorf("enroll: %v", err)
	}
	if err := paneltest.Outcome(t, issueDone); err != nil {
		t.Errorf("issue token: %v", err)
	}
	if n, _ := p.App.Infra.GetNode(ctx, nil, nodeID); n.Epoch != 1 {
		t.Fatalf("epoch %d", n.Epoch)
	}
}
