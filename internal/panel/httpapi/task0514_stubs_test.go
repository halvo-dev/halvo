package httpapi_test

import (
	"bytes"
	"net/http"
	"slices"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/paneltest"
	"github.com/halvo/halvo/internal/shared/ids"
)

// task0514StubbedOperations are the TASK-0514 contract operations that answer
// 501 until TASK-0548 implements them.
var task0514StubbedOperations = map[string]bool{
	"deleteAccountAvatar":   true,
	"deleteAdminUserAvatar": true,
	"getAvatar":             true,
	"uploadAccountAvatar":   true,
}

func (w *world) task0514StubRequests() map[string]func(string, paneltest.User) paneltest.Request {
	substitute := strings.NewReplacer("{avatar_id}", "avt_0123456789abcdefghjkmnpqrs", "{user_id}", w.owner.ID)
	requests := map[string]func(string, paneltest.User) paneltest.Request{}
	for _, rule := range permissions.Rules() {
		if task0514StubbedOperations[rule.OperationID] {
			requests[rule.OperationID] = func(cookie string, _ paneltest.User) paneltest.Request {
				return paneltest.Request{Method: rule.Method, Path: substitute.Replace(rule.Path), Cookie: cookie}
			}
		}
	}
	return requests
}

// Each stub answers 501 to a signed-in user without sudo, and only to one: the
// access class refuses everybody else before it.
//
// Task: TASK-0514 AC-02 AC-03
func TestTASK0514StubsReachTheRouter(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root, owner := p.CreateUser("root", true), p.CreateUser("owner", false)
	rootCookie, ownerCookie := p.Login(root), p.Login(owner)
	w := &world{serverID: ids.New(ids.Server), nodeID: ids.New(ids.Node), owner: owner}
	requests := w.task0514StubRequests()
	if len(requests) != len(task0514StubbedOperations) {
		t.Fatalf("got %d stub routes, want %d", len(requests), len(task0514StubbedOperations))
	}
	for id, request := range requests {
		t.Run(id, func(t *testing.T) {
			for _, c := range []struct {
				who, cookie string
				status      int
				code        apierrors.Code
			}{
				{"root", rootCookie, http.StatusNotImplemented, apierrors.NotImplemented},
				{"user", ownerCookie, http.StatusNotImplemented, apierrors.NotImplemented},
				{"anonymous", "", http.StatusUnauthorized, apierrors.Unauthorized},
			} {
				if got := p.Do(request(c.cookie, owner)); got.Status != c.status || got.Code() != string(c.code) || sessionCookie(got) != "" {
					t.Errorf("%s: %d %s, want %d %s without a cookie", c.who, got.Status, got.Body, c.status, c.code)
				}
			}
			class, _ := permissions.OperationClass(id)
			if want := map[bool]permissions.RouteClass{true: permissions.ClassApplication, false: permissions.ClassAvatar}[id == "deleteAdminUserAvatar"]; class != want {
				t.Errorf("access class %s, want %s", class, want)
			}
		})
	}
}

// No read model carries an avatar address before TASK-0548, so no client asks
// for a picture that does not exist.
//
// Task: TASK-0514 AC-03
func TestTASK0514NoAvatarAddressYet(t *testing.T) {
	p := paneltest.New(t, paneltest.Options{})
	root := p.CreateUser("root", true)
	cookie := p.Login(root)
	for _, path := range []string{"/api/client/account", "/api/application/users/" + root.ID, "/api/client/account/activity", "/api/application/activity"} {
		got := p.Do(paneltest.Request{Method: http.MethodGet, Path: path, Cookie: cookie})
		if got.Status != http.StatusOK || bytes.Contains(got.Body, []byte("avatar")) {
			t.Errorf("%s: %d %s, want 200 without an avatar", path, got.Status, got.Body)
		}
	}
	if !slices.Contains(permissions.RouteClasses(), permissions.ClassAvatar) {
		t.Error("the avatar access class is missing")
	}
}
