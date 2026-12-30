package servers_test

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/panel/servers"
)

// With AnyTag one of the tags is enough, without a tag every node fits, and the
// tags are read again under the lock of the node (S-11).
//
// Task: TASK-0528 AC-02
func TestDeployToAnyTag(t *testing.T) {
	t.Parallel()
	w := newDW(t)
	eu := w.node("node-a", 4096, []string{"eu"}, "192.0.2.10", "25565-25569")
	us := w.node("node-b", 8192, []string{"us", "ssd"}, "192.0.2.11", "25565-25569")
	asia := w.node("node-c", 16384, []string{"asia"}, "192.0.2.12", "25565-25569")
	untagged := w.node("node-d", 4096, []string{}, "192.0.2.13", "25565-25569")
	deploy := func(name string, tags []string, anyTag bool) (string, error) {
		var node string
		egg := "halvo-test-server"
		in := servers.CreateInput{Name: name, Egg: egg, Confirm: true, Deploy: &servers.DeployInput{Tags: tags, AnyTag: anyTag}}
		in.Limits.MemoryMiB, in.Limits.CPUPercent, in.Limits.DiskMiB = 512, 50, 256
		_, err := w.p.App.Servers.Create(context.Background(), paneltest.Subject(w.root), in, nil, func(srv servers.Server) ([]byte, error) {
			node = srv.NodeID
			return []byte("{}"), nil
		})
		return node, err
	}
	for i, tt := range []struct {
		tags []string
		any  bool
		want string
	}{
		{[]string{"eu", "us"}, true, us.NodeID},
		{[]string{"eu", "nowhere"}, true, eu.NodeID},
		{[]string{"ssd", "us", "us"}, true, us.NodeID},
		{nil, true, asia.NodeID},
		{[]string{"eu", "us"}, false, ""},
		{[]string{"nowhere"}, true, ""},
		{[]string{""}, true, untagged.NodeID},
		{[]string{"", "us"}, true, us.NodeID},
		{[]string{""}, false, ""},
	} {
		got, err := deploy(fmt.Sprintf("s-%d", i), tt.tags, tt.any)
		if got != tt.want || (tt.want == "") != (problem.CodeOf(err) == apierrors.NoDeployableNode) {
			t.Errorf("%v (any %v): node %q, %v", tt.tags, tt.any, got, err)
		}
	}

	var once atomic.Bool
	w.p.App.Servers.Hooks.Set(func(ctx context.Context, point string) {
		if point == servers.HookDeployCandidates && once.CompareAndSwap(false, true) {
			if _, err := w.p.Pool.Exec(ctx, `DELETE FROM infra.node_tags WHERE node_id = $1`, us.NodeID); err != nil {
				t.Error(err)
			}
		}
	})
	if got, err := deploy("late", []string{"eu", "us"}, true); got != eu.NodeID || err != nil || !once.Load() {
		t.Errorf("a node that lost its tag: %q, %v", got, err)
	}
}

// A create can bring an image that is not of the egg, which needs the
// permission for the startup, and the IO weight. The first spec has both.
//
// Task: TASK-0528 AC-02
func TestAttackCreateImageAndIOWeight(t *testing.T) {
	t.Parallel()
	g := &without{}
	w := &aw{rw: newRW(t, system(8192, 8, 1), paneltest.Options{Grants: g})}
	create := func(image *string, weight *int32) (string, error) {
		in := servers.CreateInput{Name: "own", NodeID: w.d.NodeID, Egg: "halvo-test-server", Confirm: true, CustomImage: image, IOWeight: weight}
		in.Limits.MemoryMiB, in.Limits.CPUPercent, in.Limits.DiskMiB = 512, 50, 256
		var id string
		_, err := w.p.App.Servers.Create(context.Background(), paneltest.Subject(w.root), in, nil, func(srv servers.Server) ([]byte, error) {
			id = srv.ID
			if srv.CustomImage != image || weight != nil && srv.IOWeight != *weight {
				t.Errorf("the created server has image %v and weight %d", srv.CustomImage, srv.IOWeight)
			}
			return []byte("{}"), nil
		})
		return id, err
	}
	id, err := create(ptr("example.test/own:1"), ptr[int32](70))
	if err != nil {
		t.Fatal(err)
	}
	if spec := w.spec(id); spec.GetImage() != "example.test/own:1" || spec.GetIoWeight() != 70 {
		t.Errorf("spec: image %q, weight %d", spec.GetImage(), spec.GetIoWeight())
	}
	if id, err = create(nil, nil); err != nil {
		t.Fatal(err)
	}
	if spec := w.spec(id); spec.GetImage() == "example.test/own:1" || spec.GetIoWeight() != servers.DefaultIOWeight {
		t.Errorf("a create without them: image %q, weight %d", spec.GetImage(), spec.GetIoWeight())
	}
	before := w.p.Snapshot()
	for _, tt := range []struct {
		image   *string
		weight  *int32
		without permissions.Permission
		code    apierrors.Code
		field   string
	}{
		{image: ptr("not an image"), code: apierrors.ValidationFailed, field: "/custom_image"},
		{weight: ptr[int32](9), code: apierrors.ValidationFailed, field: "/io_weight"},
		{weight: ptr[int32](1001), code: apierrors.ValidationFailed, field: "/io_weight"},
		{image: ptr("example.test/own:1"), without: permissions.AdminServersStartup, code: apierrors.Forbidden},
		{without: permissions.AdminServersCreate, code: apierrors.Forbidden},
	} {
		g.set(tt.without)
		if _, err := create(tt.image, tt.weight); problem.CodeOf(err) != tt.code || pointers(err) != tt.field {
			t.Errorf("%v %v without %q: %v %s", tt.image, tt.weight, tt.without, err, pointers(err))
		}
	}
	if w.p.Snapshot() != before {
		t.Error("a refused create left something behind")
	}
	g.set(permissions.AdminServersStartup)
	if _, err := create(nil, ptr[int32](80)); err != nil {
		t.Errorf("the weight needs no more than the create: %v", err)
	}
}
