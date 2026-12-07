//go:build halvo_dbhost

package databases_test

import (
	"context"
	"net/netip"
	"slices"
	"strconv"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/databases"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
	"github.com/halvo/halvo/internal/shared/secret"
)

func TestRealEngineSaveHostWithLiveProtection(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	admin := paneltest.Subject(p.CreateUser("real-host-admin", true))
	node := p.EnrollNode("real-host-node")
	node.MustHello(t)
	for _, name := range []string{"mysql-current", "mysql-legacy", "mariadb"} {
		t.Run(name, func(t *testing.T) {
			client, in, credential := databases.FixtureEngineForTest(t, name)
			cfg := p.Pool.Config().ConnConfig
			protection := databases.ProtectedConfig{Listeners: []string{p.PublicURL.Host}, PublicURL: p.PublicURL, DSNEndpoints: []databases.Endpoint{{Host: cfg.Host, Port: cfg.Port}}}
			client.Protection = func(ctx context.Context) (databases.Protection, error) {
				return databases.DiscoverProtection(ctx, p.Pool, protection)
			}
			s := p.App.Databases
			s.Client = client
			actual, err := client.Protection(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var livePort string
			if err := p.Pool.QueryRow(t.Context(), `SELECT current_setting('port')`).Scan(&livePort); err != nil {
				t.Fatal(err)
			}
			live, err := strconv.ParseUint(livePort, 10, 16)
			if err != nil {
				t.Fatal(err)
			}
			for _, port := range []uint16{uint16(live), cfg.Port} {
				if !slices.Contains(actual.Deny, netip.AddrPortFrom(netip.IPv4Unspecified(), port)) {
					t.Fatalf("real PostgreSQL live/mapped port unprotected: %d", port)
				}
			}
			in.Name = "Real " + name
			in.AdminUser = credential.User
			in.Password = credential.Password
			in.NodeIDs = []string{node.NodeID}
			in.ContainerAccess = []openapi.DatabaseContainerAccess{{NodeId: node.NodeID, Address: "127.0.0.1", Port: int64(in.Port)}}
			host, err := s.SaveHost(t.Context(), admin, "", in)
			if err != nil {
				t.Fatal(err)
			}
			if host.CredentialVersion != 1 || len(host.NodeIDs) != 1 || len(host.ContainerAccess) != 1 {
				t.Fatal("real host create omitted credentials or binding")
			}
			wrong := in
			wrong.Password = secret.New("WrongPrivateRootPassword")
			_, err = s.SaveHost(t.Context(), admin, host.ID, wrong)
			code(t, err, apierrors.DatabaseHostUnreachable)
			_, err = s.SaveHost(t.Context(), admin, "", wrong)
			code(t, err, apierrors.DatabaseHostUnreachable)
			saved, err := s.GetHost(t.Context(), admin, host.ID)
			if err != nil || saved.CredentialVersion != 1 || saved.Revision != host.Revision {
				t.Fatal("failed real authentication changed persisted state")
			}
			list, err := s.ListHosts(t.Context(), admin, "", 100)
			if err != nil || len(list) != 1 {
				t.Fatal("wrong password persisted a new host")
			}
			blocked := in
			blocked.Host = cfg.Host
			blocked.Port = cfg.Port
			blocked.ContainerAccess = nil
			_, err = s.SaveHost(t.Context(), admin, "", blocked)
			code(t, err, apierrors.DatabaseHostUnreachable)
			panelPort, err := strconv.ParseUint(p.PublicURL.Port(), 10, 16)
			if err != nil {
				t.Fatal(err)
			}
			blocked.Host = "127.0.0.1"
			blocked.Port = uint16(panelPort)
			blocked.ContainerAccess = []openapi.DatabaseContainerAccess{{NodeId: node.NodeID, Address: "127.0.0.1", Port: int64(panelPort)}}
			_, err = s.SaveHost(t.Context(), admin, "", blocked)
			code(t, err, apierrors.ContainerAccessProtected)
			database := ids.New(ids.Database)
			if _, err := p.Pool.Exec(t.Context(), `INSERT INTO databases.databases(id,host_id,schema,username,state,host_credential_version,created_at) VALUES($1,$2,'sabcdefgh_game','uabcdefgh_test','orphaned',1,now())`, database, host.ID); err != nil {
				t.Fatal(err)
			}
			code(t, s.DeleteHost(t.Context(), admin, host.ID), apierrors.DatabaseHostInUse)
			if _, err := p.Pool.Exec(t.Context(), `DELETE FROM databases.databases WHERE id=$1`, database); err != nil {
				t.Fatal(err)
			}
			if err := s.DeleteHost(t.Context(), admin, host.ID); err != nil {
				t.Fatal(err)
			}
		})
	}
}
