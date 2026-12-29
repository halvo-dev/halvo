package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/halvo/halvo/gen/daemonapi"
	"github.com/halvo/halvo/gen/datapath"
	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
)

// task0615Endpoints are the link endpoints (SPEC-0016 D27) in the format of
// testdata/datapath-endpoints.golden.
var task0615Endpoints = []string{
	"linkDownloadBackup GET /api/links/servers/{server_id}/backups/{backup_id}/download backup.download [] transfer query:token",
	"linkDownloadFile GET /api/links/servers/{server_id}/files/download files.read [] transfer query:token",
	"linkUploadFiles POST /api/links/servers/{server_id}/files/upload files.write [] transfer query:token",
}

func (f *roundTripFixture) LinkDownloadFile(_ context.Context, r daemonapi.LinkDownloadFileRequestObject) (daemonapi.LinkDownloadFileResponseObject, error) {
	f.record("linkDownloadFile", r)
	return daemonapi.LinkDownloadFile200ApplicationoctetStreamResponse{Body: strings.NewReader("bytes"), ContentLength: 5}, nil
}

func (f *roundTripFixture) LinkUploadFiles(_ context.Context, r daemonapi.LinkUploadFilesRequestObject) (daemonapi.LinkUploadFilesResponseObject, error) {
	f.record("linkUploadFiles", r.Params)
	return daemonapi.LinkUploadFiles200JSONResponse{Files: []daemonapi.Entry{roundTripEntry("a.txt")}}, nil
}

func (f *roundTripFixture) LinkDownloadBackup(_ context.Context, r daemonapi.LinkDownloadBackupRequestObject) (daemonapi.LinkDownloadBackupResponseObject, error) {
	f.record("linkDownloadBackup", r)
	return daemonapi.LinkDownloadBackup200ApplicationgzipResponse{Body: strings.NewReader("gzip"), ContentLength: 4}, nil
}

// The link endpoints are a table of their own: no data-path token opens them,
// and every refused token has one answer.
//
// Task: TASK-0615 AC-01 (S-02)
func TestTASK0615LinkEndpoints(t *testing.T) {
	links := datapath.LinkEndpoints()
	if len(links) != len(task0615Endpoints) {
		t.Fatalf("LinkEndpoints = %+v", links)
	}
	tables := slices.Concat(datapath.Endpoints(), datapath.PeerEndpoints(), datapath.SessionEndpoints())
	for _, e := range links {
		if !strings.HasPrefix(e.Path, linkPathRoot) || e.CredentialQuery != "token" || e.CredentialCookie != "" || e.CredentialFormField != "" {
			t.Errorf("%s = %+v", e.OperationID, e)
		}
		if _, token := datapath.Lookup(e.OperationID); token || slices.ContainsFunc(tables, func(o datapath.Endpoint) bool { return o.OperationID == e.OperationID }) {
			t.Errorf("%s is in another endpoint table too", e.OperationID)
		}
		for _, code := range linkDaemonCodes {
			if !slices.Contains(e.Errors, apierrors.Code(code)) {
				t.Errorf("%s lacks %s", e.OperationID, code)
			}
		}
		for _, code := range linkRefusedCodes {
			if slices.Contains(e.Errors, apierrors.Code(code)) {
				t.Errorf("%s lists %s: a refused token has one answer", e.OperationID, code)
			}
		}
	}
	for _, e := range tables {
		if e.CredentialQuery != "" || strings.HasPrefix(e.Path, "/api/links/") {
			t.Errorf("%s = %+v", e.OperationID, e)
		}
	}
}

// Task: TASK-0615 AC-01 (S-02)
func TestTASK0615GeneratorKeepsLinkTokensApart(t *testing.T) {
	text := daemonContractText(t)
	security := func(scheme string) string { return "- " + scheme + ": []" }
	bearer, link := security("dataPathToken"), security("linkToken")
	for name, c := range map[string]struct{ text, want string }{
		"a link token on a native route": {inOperation(t, text, "listEntries", bearer, link), "only for the link routes"},
		"a data-path token on a link":    {inOperation(t, text, "linkDownloadFile", link, bearer), "must be authorized by a link token"},
		"another method":                 {replaceOnce(t, text, "    get:\n      operationId: linkDownloadFile\n", "    put:\n      operationId: linkDownloadFile\n"), "only for the link routes"},
		"another scope":                  {inOperation(t, text, "linkDownloadFile", "x-halvo-scope: files.read\n", "x-halvo-scope: files.write\n"), "only for the link routes"},
		"another path":                   {replaceOnce(t, text, "  /api/links/servers/{server_id}/files/download:\n", "  /api/links/servers/{server_id}/files/get:\n"), "is outside"},
		"another operation":              {inOperation(t, text, "linkDownloadFile", "operationId: linkDownloadFile\n", "operationId: linkOther\n"), "only for the link routes"},
		"permissions":                    {inOperation(t, text, "linkDownloadFile", "x-halvo-data-perms: []\n", "x-halvo-data-perms: [files.read_content]\n"), "declares no data-path permissions"},
		"a second refusal":               {inOperation(t, text, "linkDownloadFile", "token_invalid, ", "token_expired, token_invalid, "), "never token_expired"},
		"a missing shared code":          {inOperation(t, text, "linkDownloadBackup", "rate_limited, ", ""), "lacks the shared code \"rate_limited\""},
		"the token in a header":          {replaceOnce(t, text, "      in: query\n      name: token\n", "      in: header\n      name: token\n"), "must be the query parameter token"},
		"multipart on a native route":    {inOperation(t, text, "writeContent", "          application/octet-stream:\n", "          multipart/form-data:\n"), "exactly the body of a link upload"},
		"another body of an upload":      {inOperation(t, text, "linkUploadFiles", "          multipart/form-data:\n", "          application/octet-stream:\n"), "exactly the body of a link upload"},
	} {
		if _, err := validateDaemonText(t, c.text); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error = %v, want %q", name, err, c.want)
		}
	}
	base, err := validateDaemonText(t, text)
	if err != nil {
		t.Fatal(err)
	}
	changed := slices.Clone(base)
	i := slices.IndexFunc(changed, func(op dataOperation) bool { return op.CredentialQuery != "" })
	changed[i].CredentialQuery = ""
	if checkDaemonAdditive(base, changed) == nil {
		t.Error("a link route may lose its credential")
	}
}

// Task: TASK-0615 AC-01 AC-03
func TestTASK0615GrantLinkToken(t *testing.T) {
	const (
		str  = protoreflect.StringKind
		u64  = protoreflect.Uint64Kind
		flag = protoreflect.BoolKind
		enum = protoreflect.EnumKind
		msg  = protoreflect.MessageKind
		one  = protoreflect.Optional
	)
	command := requireTask0511Fields(t, "Command", []task0511ProtoField{{"grant_link_token", 56, msg, one, "GrantLinkToken"}})
	if oneof := command.Fields().ByName("grant_link_token").ContainingOneof(); oneof == nil || oneof.Name() != "action" {
		t.Error("grant_link_token is not a command action")
	}
	want := []task0511ProtoField{
		{"token_sha256", 1, protoreflect.BytesKind, one, ""}, {"node_id", 2, str, one, ""}, {"server_id", 3, str, one, ""},
		{"user_id", 4, str, one, ""}, {"operation", 5, enum, one, "LinkTokenOperation"}, {"path", 6, str, one, ""},
		{"replace", 7, flag, one, ""}, {"backup_id", 8, str, one, ""}, {"download_jti", 9, str, one, ""},
		{"expires_at", 10, msg, one, "Timestamp"}, {"auth_version", 11, u64, one, ""}, {"grant_generation", 12, u64, one, ""},
	}
	if md := requireTask0511Fields(t, "GrantLinkToken", want); md.Fields().Len() != len(want) {
		t.Errorf("GrantLinkToken has %d fields, want %d: it must never carry the token", md.Fields().Len(), len(want))
	}
	// One operation per link endpoint.
	if n := daemonv1.LinkTokenOperation(0).Descriptor().Values().Len() - 1; n != len(datapath.LinkEndpoints()) {
		t.Errorf("%d link operations, %d link endpoints", n, len(datapath.LinkEndpoints()))
	}
}
