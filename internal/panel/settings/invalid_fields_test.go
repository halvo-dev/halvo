package settings_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/internal/panel/paneltest"
)

// A refused update names every setting it refuses, with the pointer and the
// code and never the value: it can be a secret (SPEC-0008 D20).
func TestInvalidSettingsNameTheirFields(t *testing.T) {
	const refused = "planted-refused-value"
	p := paneltest.New(t, paneltest.Options{})
	sudo := p.SudoLogin(p.CreateUser("root", true))
	res := p.Do(paneltest.Request{Method: http.MethodPatch, Path: "/api/application/settings", Cookie: sudo, Body: map[string]any{"values": map[string]any{
		"mail.password": refused + "\n", "mail.encryption": refused, "activity.retention_days": refused, "app.name": "Panel",
	}}})
	var body struct {
		Errors []map[string]string `json:"errors"`
	}
	res.JSON(t, &body)
	want := []string{"/values/activity.retention_days", "/values/mail.encryption", "/values/mail.password"}
	var got []string
	for _, e := range body.Errors {
		if len(e) != 2 || e["code"] != string(apierrors.SettingInvalid) {
			t.Errorf("the entry %v, want only the pointer and the code", e)
		}
		got = append(got, e["pointer"])
	}
	if res.Status != http.StatusUnprocessableEntity || res.Code() != string(apierrors.SettingInvalid) || !slices.Equal(got, want) {
		raw, _ := json.Marshal(want)
		t.Errorf("%d %s, want setting_invalid at %s", res.Status, res.Body, raw)
	}
	if strings.Contains(string(res.Body), refused) || strings.Contains(p.Logs.String(), refused) {
		t.Error("the refused value is in the answer or in the log")
	}
}
