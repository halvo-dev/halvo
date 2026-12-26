package httpapi

import "net/http"

// TASK-0510 contract stub: the egg bulk update answers 501 not_implemented
// until its owner task implements it (SPEC-0015 D40 precedent). Only the
// router's session and account checks run before it; the permission is
// checked by the handler of the implementing task.

func (s *wowStubs) ApplyEggUpdates(w http.ResponseWriter, r *http.Request) {
	s.notImplemented(w, r)
}
