package httpapi

import (
	"net/http"

	openapi "github.com/halvo/halvo/gen/openapi"
)

// TASK-0514 contract stubs of the avatar operations (SPEC-0009 D102, D104)
// answer 501 not_implemented until TASK-0548 implements them. Only the router's
// session, access class and account checks run before them; a stub reads no
// body, stores nothing and contacts no outside service. TASK-0548 checks who
// may see an avatar and, for deleteAdminUserAvatar, admin.users.manage and the
// target dominance rule.

func (s *wowStubs) GetAvatar(w http.ResponseWriter, r *http.Request, _ openapi.AvatarID, _ openapi.GetAvatarParams) {
	s.notImplemented(w, r)
}

func (s *wowStubs) UploadAccountAvatar(w http.ResponseWriter, r *http.Request) {
	s.notImplemented(w, r)
}

func (s *wowStubs) DeleteAccountAvatar(w http.ResponseWriter, r *http.Request) {
	s.notImplemented(w, r)
}

func (s *wowStubs) DeleteAdminUserAvatar(w http.ResponseWriter, r *http.Request, _ openapi.AdminUserID) {
	s.notImplemented(w, r)
}
