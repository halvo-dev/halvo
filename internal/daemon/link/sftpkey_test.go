package link

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"log/slog"
	"net/netip"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"connectrpc.com/connect/v2"
	"golang.org/x/crypto/ssh"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/proto/halvo/daemon/v1/daemonv1connect"
	"github.com/halvo/halvo/internal/daemon/sftp"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

// SPEC-0009 AC-14, D22, D42: AuthenticateSftpKey carries the verified key
// and only the named server (S-04); the grant must be PUBLIC_KEY with a valid
// sshk_ ID and the fingerprint of the key sent; password grants carry no key
// fields; every renewal carries the lease's method and key.
// AC: SPEC-0009 AC-14
func TestSftpKeyRPCs(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ssh.NewPublicKey(pub)
	if err != nil {
		t.Fatal(err)
	}
	fp := ssh.FingerprintSHA256(key)
	synctest.Test(t, func(t *testing.T) {
		h := newLinkHarness(t)
		defer h.close()
		auth := Authenticator{Client: h.client}
		user, srv, keyID := sftpTestUserID, sftpTestServerIDRegress, sftpTestSSHKeyID
		now := time.Now()
		grant := func(m daemonv1.SftpAuthMethod, keyID, fp string) *daemonv1.AuthenticateSftpResponse {
			return &daemonv1.AuthenticateSftpResponse{UserId: user, Perms: []string{"files.read"}, AuthenticatedAt: timestamppb.New(now), LeaseExpiresAt: timestamppb.New(now.Add(10 * time.Minute)), AuthVersion: 4, GrantGeneration: 2,
				AuthMethod: m, SshKeyId: keyID, KeyFingerprint: fp}
		}
		var keyAnswer, pwAnswer func(proto.Message) (proto.Message, error)
		var leases []*daemonv1.SftpLease
		h.rpc = func(procedure string, req proto.Message) (proto.Message, error) {
			switch procedure {
			case daemonv1connect.NodeLinkAuthenticateSftpKeyProcedure:
				return keyAnswer(req)
			case daemonv1connect.NodeLinkAuthenticateSftpProcedure:
				return pwAnswer(req)
			case daemonv1connect.NodeLinkRenewSftpSessionsProcedure:
				res := &daemonv1.RenewSftpSessionsResponse{}
				for _, l := range req.(*daemonv1.RenewSftpSessionsRequest).GetLeases() {
					leases = append(leases, l)
					res.Renewals = append(res.Renewals, &daemonv1.SftpLeaseRenewal{SessionId: l.GetSessionId(), Valid: true, Perms: []string{"files.read"}, LeaseExpiresAt: timestamppb.New(now.Add(10 * time.Minute))})
				}
				return res, nil
			}
			return nil, connect.NewError(connect.CodeUnimplemented, "x")
		}
		var logs strings.Builder
		h.client.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
		kc := sftp.KeyCredentials{Username: "alice", ServerID: srv, KeyType: key.Type(), KeyBlob: key.Marshal(), Fingerprint: fp, ClientIP: netip.MustParseAddr("::ffff:192.0.2.5")}
		keyAnswer = func(req proto.Message) (proto.Message, error) {
			r := req.(*daemonv1.AuthenticateSftpKeyRequest)
			if r.GetUsername() != "alice" || r.GetServerId() != srv || r.GetKeyType() != ssh.KeyAlgoED25519 || !bytes.Equal(r.GetKeyBlob(), key.Marshal()) || r.GetClientIp() != "192.0.2.5" {
				t.Error("request", r.GetUsername(), r.GetServerId(), r.GetKeyType(), r.GetClientIp())
			}
			return &daemonv1.AuthenticateSftpKeyResponse{Grant: grant(daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_PUBLIC_KEY, keyID, fp)}, nil
		}
		g, err := auth.AuthenticateKey(context.Background(), kc)
		if err != nil || g.UserID != user || g.ServerID != srv || g.AuthMethod != sftp.AuthPublicKey || g.SSHKeyID != keyID || g.KeyFingerprint != fp || !g.Perms.Read || g.AuthVersion != 4 {
			t.Fatal(g, err)
		}
		noAuthVersion := grant(daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_PUBLIC_KEY, keyID, fp)
		noAuthVersion.AuthVersion = 0
		for name, res := range map[string]*daemonv1.AuthenticateSftpKeyResponse{
			"no grant":          {},
			"password method":   {Grant: grant(daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_PASSWORD, keyID, fp)},
			"unspecified":       {Grant: grant(daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_UNSPECIFIED, keyID, fp)},
			"invalid key ID":    {Grant: grant(daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_PUBLIC_KEY, ids.New(ids.Passkey), fp)},
			"other fingerprint": {Grant: grant(daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_PUBLIC_KEY, keyID, "SHA256:other")},
			"no auth version":   {Grant: noAuthVersion},
		} {
			keyAnswer = func(proto.Message) (proto.Message, error) { return res, nil }
			if _, err := auth.AuthenticateKey(context.Background(), kc); !errors.Is(err, sftp.ErrAuthFailed) {
				t.Fatal(name, err)
			}
		}
		for code, want := range map[connect.Code]error{connect.CodeUnauthenticated: sftp.ErrAuthFailed, connect.CodeResourceExhausted: sftp.ErrRateLimited, connect.CodeUnavailable: sftp.ErrUnavailable, connect.CodeUnimplemented: sftp.ErrUnavailable} {
			keyAnswer = func(proto.Message) (proto.Message, error) { return nil, connect.NewError(code, "x") }
			if _, err := auth.AuthenticateKey(context.Background(), kc); !errors.Is(err, want) {
				t.Fatal(code, err)
			}
		}

		creds := sftp.Credentials{Username: "alice", ServerID: srv, Password: secret.New(sftpTestPhrase), ClientIP: netip.MustParseAddr("192.0.2.5")}
		for name, c := range map[string]struct {
			res *daemonv1.AuthenticateSftpResponse
			ok  bool
		}{
			"password":    {grant(daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_PASSWORD, "", ""), true},
			"unspecified": {grant(daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_UNSPECIFIED, "", ""), true},
			"public key":  {grant(daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_PUBLIC_KEY, "", ""), false},
			"key ID":      {grant(daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_PASSWORD, keyID, ""), false},
			"fingerprint": {grant(daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_PASSWORD, "", fp), false},
		} {
			pwAnswer = func(proto.Message) (proto.Message, error) { return c.res, nil }
			g, err := auth.Authenticate(context.Background(), creds)
			if c.ok != (err == nil) || (c.ok && g.AuthMethod != sftp.AuthPassword) {
				t.Fatal(name, g, err)
			}
		}
		if strings.Contains(logs.String(), sftpTestPhrase) {
			t.Fatal("password logged", logs.String())
		}

		sid1, sid2 := ids.New(ids.Command), ids.New(ids.Command)
		_, err = auth.Renew(context.Background(), []sftp.Lease{
			{SessionID: sid1, UserID: user, ServerID: srv, AuthenticatedAt: now, AuthVersion: 4, GrantGeneration: 2, AuthMethod: sftp.AuthPublicKey, SSHKeyID: keyID, KeyFingerprint: fp},
			{SessionID: sid2, UserID: user, ServerID: srv, AuthenticatedAt: now, AuthVersion: 4, GrantGeneration: 2, AuthMethod: sftp.AuthPassword},
		})
		if err != nil || len(leases) != 2 {
			t.Fatal(len(leases), err)
		}
		if l := leases[0]; l.GetAuthMethod() != daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_PUBLIC_KEY || l.GetSshKeyId() != keyID || l.GetKeyFingerprint() != fp {
			t.Fatal("key lease", l)
		}
		if l := leases[1]; l.GetAuthMethod() != daemonv1.SftpAuthMethod_SFTP_AUTH_METHOD_PASSWORD || l.GetSshKeyId() != "" || l.GetKeyFingerprint() != "" {
			t.Fatal("password lease", l)
		}
	})
}
