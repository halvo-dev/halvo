package databases_test

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

func code(t *testing.T, err error, want apierrors.Code) {
	t.Helper()
	var p *problem.Error
	if !errors.As(err, &p) || p.Code != want {
		t.Fatalf("error=%v want=%s", err, want)
	}
}

func TestHostsPersistenceCredentialsAndImmutability(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := paneltest.Subject(p.CreateUser("databaseadmin", true))
	user := paneltest.Subject(p.CreateUser("databaseuser", false))
	s := p.App.Databases
	s.Client = &databases.Client{Protection: func(context.Context) (databases.Protection, error) {
		return databases.Protection{Deny: []netip.AddrPort{netip.MustParseAddrPort("0.0.0.0:15432"), netip.MustParseAddrPort("0.0.0.0:8443")}}, nil
	}}
	fingerprint := databases.Fingerprint{Engine: "mysql", Version: "8.0.46", GrantEscape: "escaped"}
	s.TestConnection = func(ctx context.Context, _ databases.HostInput, _ databases.Credential) (databases.Fingerprint, error) {
		// Acquiring a lock in a separate transaction proves no host write lock
		// spans the network probe, including on an update.
		tx, err := p.Pool.Begin(ctx)
		if err != nil {
			return databases.Fingerprint{}, err
		}
		defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
		if _, err = tx.Exec(ctx, `LOCK TABLE databases.hosts IN ACCESS EXCLUSIVE MODE NOWAIT`); err != nil {
			return databases.Fingerprint{}, err
		}
		return fingerprint, nil
	}
	in := databases.HostInput{Name: "Game databases", Host: "127.0.0.1", Port: 3306, AdminUser: "root", Password: secret.New("initial-private-password"), AllowPrivate: true}
	_, err := s.SaveHost(t.Context(), user, "", in)
	code(t, err, apierrors.Forbidden)
	h, err := s.SaveHost(t.Context(), admin, "", in)
	if err != nil {
		t.Fatal(err)
	}
	if h.TLSMode != "verify_identity" || h.DisplayAddress != in.Host || h.CredentialVersion != 1 {
		t.Fatalf("defaults=%+v", h)
	}
	defer func() {
		if err := s.DeleteHost(t.Context(), admin, h.ID); err != nil {
			t.Error(err)
		}
	}()
	first, err := s.PinnedCredential(t.Context(), h.ID, 1)
	if err != nil || first.User != "root" || !first.Password.Equal(in.Password) {
		t.Fatalf("credential mismatch: %v", err)
	}
	for _, entry := range []struct {
		user     string
		password secret.Secret
	}{{"operator", secret.Secret{}}, {"operator", secret.New("replacement-private-password")}} {
		in.AdminUser = entry.user
		in.Password = entry.password
		h, err = s.SaveHost(t.Context(), admin, h.ID, in)
		if err != nil {
			t.Fatal(err)
		}
	}
	if h.CredentialVersion != 3 {
		t.Fatalf("version=%d", h.CredentialVersion)
	}
	retained, err := s.PinnedCredential(t.Context(), h.ID, 1)
	if err != nil || retained.User != "root" || !retained.Password.Equal(first.Password) {
		t.Fatal("pinned pair changed")
	}
	second, err := s.PinnedCredential(t.Context(), h.ID, 2)
	if err != nil || second.User != "operator" || !second.Password.Equal(first.Password) {
		t.Fatal("user change combined wrong password")
	}
	current, err := s.PinnedCredential(t.Context(), h.ID, 3)
	if err != nil || !current.Password.Equal(in.Password) {
		t.Fatal("password rotation failed")
	}
	var encrypted []byte
	if err := p.Pool.QueryRow(t.Context(), `SELECT password FROM databases.host_credentials WHERE host_id=$1 AND version=3`, h.ID).Scan(&encrypted); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encrypted), in.Password.Reveal()) || !strings.Contains(string(encrypted), "wrapped") {
		t.Fatal("password not envelope encrypted")
	}
	view, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{"private-password", "admin_password", "credential_version", "ca_pem"} {
		if strings.Contains(string(view), fragment) {
			t.Fatalf("read model leaks %s", fragment)
		}
	}
	list, err := s.ListHosts(t.Context(), admin, "", 100)
	if err != nil || len(list) != 1 {
		t.Fatalf("list=%d err=%v", len(list), err)
	}
	_, err = s.GetHost(t.Context(), user, h.ID)
	code(t, err, apierrors.Forbidden)
	_, err = s.TestHost(t.Context(), admin, h.ID)
	if err != nil {
		t.Fatal(err)
	}
	// A nullable server is the orphan case: it must still pin the host.
	databaseID := ids.New(ids.Database)
	_, err = p.Pool.Exec(t.Context(), `INSERT INTO databases.databases(id,host_id,schema,username,state,host_credential_version,created_at) VALUES($1,$2,'sabcdefgh_game','uabcdefgh_test','orphaned',1,now())`, databaseID, h.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*databases.HostInput){func(v *databases.HostInput) { v.Host = "localhost" }, func(v *databases.HostInput) { v.Port = 3307 }} {
		changed := in
		mutate(&changed)
		_, err = s.SaveHost(t.Context(), admin, h.ID, changed)
		code(t, err, apierrors.DatabaseHostInUse)
	}
	fingerprint.Engine = "mariadb"
	_, err = s.SaveHost(t.Context(), admin, h.ID, in)
	code(t, err, apierrors.DatabaseHostInUse)
	fingerprint.Engine = "mysql"
	// D70/D76: a host with databases keeps its grant_escape on re-save.
	fingerprint.GrantEscape = "literal"
	_, err = s.SaveHost(t.Context(), admin, h.ID, in)
	code(t, err, apierrors.DatabaseHostInUse)
	unchanged, err := s.GetHost(t.Context(), admin, h.ID)
	if err != nil || unchanged.GrantEscape != "escaped" || unchanged.Revision != h.Revision {
		t.Fatal("grant mode change was saved while the host has databases")
	}
	fingerprint.GrantEscape = "escaped"
	code(t, s.DeleteHost(t.Context(), admin, h.ID), apierrors.DatabaseHostInUse)
	if _, err = p.Pool.Exec(t.Context(), `DELETE FROM databases.databases WHERE id=$1`, databaseID); err != nil {
		t.Fatal(err)
	}
	// Reconstructing a service (panel restart) retains every credential version.
	restarted := &databases.Service{Pool: p.Pool, Master: s.Master}
	retained, err = restarted.PinnedCredential(t.Context(), h.ID, 1)
	if err != nil || !retained.Password.Equal(first.Password) {
		t.Fatal("credential did not survive restart")
	}

	t.Run("connection-failure-does-not-save", func(t *testing.T) {
		oldProbe := s.TestConnection
		s.TestConnection = func(context.Context, databases.HostInput, databases.Credential) (databases.Fingerprint, error) {
			return databases.Fingerprint{}, problem.New(apierrors.DatabaseHostUnreachable, "")
		}
		defer func() { s.TestConnection = oldProbe }()
		_, err := s.SaveHost(t.Context(), admin, "", in)
		code(t, err, apierrors.DatabaseHostUnreachable)
		list, err := s.ListHosts(t.Context(), admin, "", 100)
		if err != nil || len(list) != 1 {
			t.Fatal("failed probe saved a host")
		}
	})

	t.Run("node-binding-and-protection", func(t *testing.T) {
		node := p.EnrollNode("database-node").NodeID
		bound := in
		bound.Password = secret.New("fresh-password-for-port-change")
		bound.NodeIDs = []string{node}
		bound.ContainerAccess = []openapi.DatabaseContainerAccess{{NodeId: node, Address: "127.0.0.1", Port: 15432}}
		bound.Port = 15432
		_, err := s.SaveHost(t.Context(), admin, h.ID, bound)
		code(t, err, apierrors.ContainerAccessProtected)
		bound.Port = 3306
		bound.ContainerAccess[0].Port = 3306
		if _, err := p.Pool.Exec(t.Context(), `UPDATE infra.nodes SET api_port=27345 WHERE id=$1`, node); err != nil {
			t.Fatal(err)
		}
		apiProtected := bound
		apiProtected.Port = 27345
		apiProtected.ContainerAccess = []openapi.DatabaseContainerAccess{{NodeId: node, Address: "127.0.0.1", Port: 27345}}
		_, err = s.SaveHost(t.Context(), admin, h.ID, apiProtected)
		code(t, err, apierrors.ContainerAccessProtected)
		h, err = s.SaveHost(t.Context(), admin, h.ID, bound)
		if err != nil {
			t.Fatal(err)
		}
		if len(h.NodeIDs) != 1 || len(h.ContainerAccess) != 1 {
			t.Fatal("binding not retained")
		}
		bound.NodeIDs = []string{ids.New(ids.Node)}
		_, err = s.SaveHost(t.Context(), admin, h.ID, bound)
		code(t, err, apierrors.ValidationFailed)
		bound.NodeIDs = []string{node}
		bound.ContainerAccess[0].Port = 3307
		_, err = s.SaveHost(t.Context(), admin, h.ID, bound)
		code(t, err, apierrors.ValidationFailed)
		bound.ContainerAccess[0].Port = 3306
		bound.Password = secret.New("peer-private-password")
		peers := []string{}
		defer func() {
			for _, id := range peers {
				if err := s.DeleteHost(t.Context(), admin, id); err != nil {
					t.Error(err)
				}
			}
		}()
		for i := 0; i < 15; i++ {
			peer, err := s.SaveHost(t.Context(), admin, "", bound)
			if err != nil {
				t.Fatal(err)
			}
			peers = append(peers, peer.ID)
		}
		_, err = s.SaveHost(t.Context(), admin, "", bound)
		code(t, err, apierrors.ValidationFailed)
	})

	t.Run("stored-password-cannot-be-redirected", func(t *testing.T) {
		base := in
		base.Password = secret.New("write-only-admin-password")
		victim, err := s.SaveHost(t.Context(), admin, "", base)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := s.DeleteHost(t.Context(), admin, victim.ID); err != nil {
				t.Error(err)
			}
		}()
		oldProbe := s.TestConnection
		defer func() { s.TestConnection = oldProbe }()
		calls := 0
		s.TestConnection = func(context.Context, databases.HostInput, databases.Credential) (databases.Fingerprint, error) {
			calls++
			return fingerprint, nil
		}
		tlsServer := httptest.NewTLSServer(http.NotFoundHandler())
		defer tlsServer.Close()
		ca := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tlsServer.Certificate().Raw}))
		for _, mutate := range []func(*databases.HostInput){func(v *databases.HostInput) { v.Host = "db.attacker.example" }, func(v *databases.HostInput) { v.Port = 3307 }, func(v *databases.HostInput) { v.TLSMode = "required" }, func(v *databases.HostInput) { v.TLSMode = "verify_ca" }, func(v *databases.HostInput) { v.TLSMode = "disabled" }, func(v *databases.HostInput) { v.CAPEM = &ca }} {
			attack := base
			attack.Password = secret.Secret{}
			mutate(&attack)
			_, err := s.SaveHost(t.Context(), admin, victim.ID, attack)
			code(t, err, apierrors.ValidationFailed)
			var problemError *problem.Error
			if !errors.As(err, &problemError) || len(problemError.Fields) != 1 || problemError.Fields[0].Pointer != "/admin_password" {
				t.Fatalf("wrong re-entry field: %v", err)
			}
			if calls != 0 {
				t.Fatal("stored write-only password reached a changed destination")
			}
		}
		attack := base
		attack.Host = "db.attacker.example"
		attack.TLSMode = "required"
		attack.Password = secret.New("newly-entered-password")
		if _, err := s.SaveHost(t.Context(), admin, victim.ID, attack); err != nil {
			t.Fatal(err)
		}
		if calls != 1 {
			t.Fatal("fresh password was not tested")
		}
	})

	t.Run("concurrent-saves-fence-credentials", func(t *testing.T) {
		ready := make(chan struct{}, 2)
		release := make(chan struct{})
		s.TestConnection = func(context.Context, databases.HostInput, databases.Credential) (databases.Fingerprint, error) {
			ready <- struct{}{}
			<-release
			return fingerprint, nil
		}
		var wg sync.WaitGroup
		errs := make(chan error, 2)
		for i := 0; i < 2; i++ {
			wg.Go(func() {
				next := in
				next.Password = secret.New("concurrent-private-password")
				_, err := s.SaveHost(t.Context(), admin, h.ID, next)
				errs <- err
			})
		}
		<-ready
		<-ready
		close(release)
		wg.Wait()
		close(errs)
		ok, conflict := 0, 0
		for err := range errs {
			if err == nil {
				ok++
			} else {
				code(t, err, apierrors.Conflict)
				conflict++
			}
		}
		if ok != 1 || conflict != 1 {
			t.Fatalf("saves ok=%d conflict=%d", ok, conflict)
		}
	})
}
