package main

import (
	"context"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"

	catalogerrors "github.com/halvo/halvo/gen/errors"
	panel "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/gen/permissions"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/gen/proto/halvo/daemon/v1/daemonv1connect"
	"google.golang.org/protobuf/proto"
)

func TestGeneratedErrorCatalog(t *testing.T) {
	for code, want := range map[catalogerrors.Code]int{
		catalogerrors.BadRequest: 400, catalogerrors.Conflict: 409,
		catalogerrors.Internal: 500, catalogerrors.NotFound: 404,
		catalogerrors.Unauthorized: 401, catalogerrors.Forbidden: 403,
		catalogerrors.ValidationFailed: 422, catalogerrors.RateLimited: 429,
	} {
		if status, ok := code.HTTPStatus(); !ok || status != want {
			t.Errorf("%s status = %d, %v", code, status, ok)
		}
		if definition, ok := catalogerrors.Describe(code); !ok || definition.Title == "" || definition.Type != "urn:halvo:problem:"+string(code) {
			t.Errorf("%s definition = %+v, %v", code, definition, ok)
		}
	}
	if _, ok := catalogerrors.Code("unknown").HTTPStatus(); ok {
		t.Fatal("unknown error code has a status")
	}
	if _, ok := catalogerrors.Describe("unknown"); ok {
		t.Fatal("unknown error code has a definition")
	}
}

func TestGeneratedProblemResponse(t *testing.T) {
	definition, ok := catalogerrors.Describe(catalogerrors.Conflict)
	if !ok {
		t.Fatal("missing conflict problem")
	}
	response := panel.GetHealthdefaultApplicationProblemPlusJSONResponse{
		StatusCode: definition.Status,
		Body: panel.Problem{
			Code:   catalogerrors.Conflict,
			Type:   panel.ProblemType(definition.Type),
			Title:  definition.Title,
			Status: panel.ProblemStatus(definition.Status),
		},
	}
	recorder := httptest.NewRecorder()
	if err := response.VisitGetHealthResponse(recorder); err != nil {
		t.Fatal(err)
	}
	if recorder.Code != http.StatusConflict || recorder.Header().Get("Content-Type") != "application/problem+json" {
		t.Fatalf("unexpected problem response: %+v", recorder)
	}
	var problem panel.Problem
	if err := json.Unmarshal(recorder.Body.Bytes(), &problem); err != nil {
		t.Fatal(err)
	}
	if problem.Code != catalogerrors.Conflict || string(problem.Type) != definition.Type || problem.Title != definition.Title || int(problem.Status) != recorder.Code {
		t.Fatalf("problem = %+v", problem)
	}
}

func TestGeneratedPermissions(t *testing.T) {
	want := []permissions.Permission{permissions.AdminEggsManage, permissions.AdminEggsRead, permissions.AdminNodesManage, permissions.AdminServersAllocations, permissions.AdminServersCreate, permissions.AdminServersDelete, permissions.AdminServersDetails, permissions.AdminServersRead, permissions.AdminServersReinstall, permissions.AdminServersResources, permissions.AdminServersStartup, permissions.AdminServersSuspend, permissions.AdminServersUnlimited, permissions.AdminUsersRead,
		permissions.ServerAllocationsCreate, permissions.ServerAllocationsDelete, permissions.ServerAllocationsRead, permissions.ServerAllocationsUpdate, permissions.ServerConsoleCommand, permissions.ServerConsoleRead, permissions.ServerDetailsRead, permissions.ServerFilesArchive, permissions.ServerFilesCreate, permissions.ServerFilesDelete, permissions.ServerFilesRead, permissions.ServerFilesReadContent, permissions.ServerFilesSftp, permissions.ServerFilesUpdate, permissions.ServerPowerRestart, permissions.ServerPowerStart, permissions.ServerPowerStop,
		permissions.ServerSettingsReinstall, permissions.ServerSettingsRename, permissions.ServerStartupImage, permissions.ServerStartupRead, permissions.ServerStartupUpdate, permissions.ServerSubusersCreate, permissions.ServerSubusersDelete, permissions.ServerSubusersRead, permissions.ServerSubusersUpdate}
	what := append(want, spec0006PermissionKeys...)
	what = append(what, spec0007PermissionKeys...)
	what = append(what, spec0008PermissionKeys...)
	what = append(what, spec0009PermissionKeys...)
	what = append(what, spec0010PermissionKeys...)
	what = append(what, spec0011PermissionKeys...)
	what = append(what, spec0012PermissionKeys...)
	what = append(what, spec0014PermissionKeys...)
	what = append(what, task0491PermissionKeys...)
	what = append(what, task0508PermissionKeys...)
	what = append(what, task0509PermissionKeys...)
	what = append(what, task0510PermissionKeys...)
	slices.Sort(what)
	want = what
	if !slices.Equal(permissions.All(), want) {
		t.Fatalf("permissions = %v", permissions.All())
	}
	mutated := permissions.All()
	mutated[0] = "invalid"
	if !slices.Equal(permissions.All(), want) {
		t.Fatal("All exposes mutable catalog state")
	}
	for _, key := range want {
		metadata, ok := permissions.Describe(key)
		if !ok || metadata.Key != key || metadata.Group == "" || metadata.Action == "" || metadata.DescriptionEN == "" || metadata.DescriptionDE == "" || metadata.Scope == "" || len(metadata.GrantableTo) == 0 {
			t.Fatalf("missing metadata for %s: %+v", key, metadata)
		}
		metadata.GrantableTo[0] = "invalid"
		fresh, _ := permissions.Describe(key)
		if fresh.GrantableTo[0] == "invalid" {
			t.Fatal("Describe exposes mutable catalog state")
		}
	}
	if _, ok := permissions.Describe("unknown"); ok {
		t.Fatal("unknown permission has metadata")
	}
}

// This fixture exercises only generated transport code, without an application
// server; operations other than GetHealth are not implemented.
type healthFixture struct{ panel.StrictServerInterface }

func (healthFixture) GetHealth(context.Context, panel.GetHealthRequestObject) (panel.GetHealthResponseObject, error) {
	return panel.GetHealth200JSONResponse{Status: panel.Ok, Version: "test"}, nil
}

func TestGeneratedHealthServeMux(t *testing.T) {
	mux := http.NewServeMux()
	adapter := panel.HandlerFromMux(panel.NewStrictHandler(healthFixture{}, nil), mux)
	response := httptest.NewRecorder()
	adapter.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/client/health", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d", response.Code)
	}
	var health panel.Health
	if err := json.Unmarshal(response.Body.Bytes(), &health); err != nil {
		t.Fatal(err)
	}
	if health.Status != panel.Ok || health.Version != "test" {
		t.Fatalf("health = %+v", health)
	}
	if panel.HealthStatus("invalid").Valid() {
		t.Fatal("invalid health status accepted")
	}
}

func TestGeneratedNodeLink(t *testing.T) {
	original := &daemonv1.HelloRequest{Version: "test"}
	wire, err := proto.Marshal(original)
	if err != nil {
		t.Fatal(err)
	}
	var decoded daemonv1.HelloRequest
	if err := proto.Unmarshal(wire, &decoded); err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(original, &decoded) {
		t.Fatal("HelloRequest round trip changed the message")
	}
	service := daemonv1.File_halvo_daemon_v1_node_link_proto.Services().ByName("NodeLink")
	hello := service.Methods().ByName("Hello")
	if string(hello.Input().Name()) != "HelloRequest" || string(hello.Output().Name()) != "HelloResponse" {
		t.Fatal("unexpected Hello signature")
	}
	connect := service.Methods().ByName("Connect")
	if !connect.IsStreamingClient() || !connect.IsStreamingServer() {
		t.Fatal("Connect is not bidirectional")
	}
	if daemonv1connect.NodeLinkHelloProcedure != "/halvo.daemon.v1.NodeLink/Hello" || daemonv1connect.NodeLinkConnectProcedure != "/halvo.daemon.v1.NodeLink/Connect" {
		t.Fatal("unexpected Connect procedure")
	}
}

func TestGeneratedFilesHaveHeaders(t *testing.T) {
	generated := os.DirFS("../../gen")
	err := fs.WalkDir(generated, ".", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") {
			return nil
		}
		data, err := fs.ReadFile(generated, path)
		if err != nil {
			return err
		}
		if !strings.Contains(string(data), "Code generated ") || !strings.Contains(string(data), "DO NOT EDIT.") {
			t.Errorf("%s has no generated header", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestToolchainIsolation(t *testing.T) {
	mainModule, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	for _, dependency := range []string{"\ntool ", "github.com/bufbuild/", "github.com/oapi-codegen/oapi-codegen"} {
		if strings.Contains(string(mainModule), dependency) {
			t.Fatalf("tool requirement leaked into main module: %s", dependency)
		}
	}
	toolModule, err := os.ReadFile("toolchain.mod")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(toolModule), "\ntool (") {
		t.Fatal("isolated tool directives are missing")
	}
}
