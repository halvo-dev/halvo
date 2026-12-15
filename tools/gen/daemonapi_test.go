package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/halvo/halvo/gen/daemonapi"
	catalogerrors "github.com/halvo/halvo/gen/errors"
)

const roundTripServer = "srv_01m834d12we2e8b2v8d8353hcz"

var roundTripTime = time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)

func roundTripEntry(name string) daemonapi.Entry {
	return daemonapi.Entry{Name: name, Type: daemonapi.EntryTypeFile, Size: 42, Mode: "0644", ModifiedAt: roundTripTime, Addressable: true}
}

func roundTripOperation() daemonapi.FileOperation {
	total := int64(1000)
	errorType := "operation_canceled"
	finished := roundTripTime.Add(time.Minute)
	return daemonapi.FileOperation{Id: "fop_01m834d12we2e8b2v8d8353hcz", Kind: daemonapi.FileOperationKindExtract, State: daemonapi.FileOperationCanceled,
		Progress: daemonapi.FileOperationProgress{Entries: 3, ProcessedBytes: 10, TotalBytes: &total}, SkippedEntries: 1, ErrorType: &errorType,
		CreatedAt: roundTripTime, FinishedAt: &finished}
}

// roundTripFixture implements every File API operation: it records the
// decoded request object and answers with a fixed response.
type roundTripFixture struct{ got map[string]any }

func (f *roundTripFixture) record(id string, request any) { f.got[id] = request }

func (f *roundTripFixture) ListEntries(_ context.Context, r daemonapi.ListEntriesRequestObject) (daemonapi.ListEntriesResponseObject, error) {
	f.record("listEntries", r)
	return daemonapi.ListEntries200JSONResponse{Path: r.Params.Path, Entries: []daemonapi.Entry{roundTripEntry("a.txt")}, Truncated: true,
		Usage: daemonapi.Usage{UsedBytes: 1, QuotaBytes: 2, ReconciledAt: &roundTripTime}}, nil
}

func (f *roundTripFixture) ReadContent(_ context.Context, r daemonapi.ReadContentRequestObject) (daemonapi.ReadContentResponseObject, error) {
	f.record("readContent", r)
	etag, mode, modified := `"v1"`, "0644", "Mon, 23 Nov 2026 12:00:00 GMT"
	return daemonapi.ReadContent200ApplicationoctetStreamResponse{Body: strings.NewReader("content"), ContentLength: 7,
		Headers: daemonapi.ReadContent200ResponseHeaders{ETag: &etag, XHalvoFileMode: &mode, LastModified: &modified}}, nil
}

func (f *roundTripFixture) WriteContent(_ context.Context, r daemonapi.WriteContentRequestObject) (daemonapi.WriteContentResponseObject, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	f.record("writeContent", struct {
		Request daemonapi.WriteContentRequestObject
		Body    string
	}{daemonapi.WriteContentRequestObject{ServerId: r.ServerId, Params: r.Params}, string(body)})
	etag := `"v2"`
	if r.Params.Mode == daemonapi.WriteContentParamsModeCreate {
		return daemonapi.WriteContent201JSONResponse{Body: roundTripEntry("new.txt"), Headers: daemonapi.WriteContent201ResponseHeaders{ETag: &etag}}, nil
	}
	return daemonapi.WriteContent200JSONResponse{Body: roundTripEntry("old.txt"), Headers: daemonapi.WriteContent200ResponseHeaders{ETag: &etag}}, nil
}

func (f *roundTripFixture) DownloadFile(_ context.Context, r daemonapi.DownloadFileRequestObject) (daemonapi.DownloadFileResponseObject, error) {
	f.record("downloadFile", *r.Body)
	disposition := "attachment; filename*=UTF-8''a.txt"
	return daemonapi.DownloadFile200ApplicationoctetStreamResponse{Body: strings.NewReader("bytes"), ContentLength: 5,
		Headers: daemonapi.DownloadFile200ResponseHeaders{ContentDisposition: &disposition}}, nil
}

func (f *roundTripFixture) MoveEntries(_ context.Context, r daemonapi.MoveEntriesRequestObject) (daemonapi.MoveEntriesResponseObject, error) {
	f.record("moveEntries", *r.Body)
	code := string(catalogerrors.FileExists)
	return daemonapi.MoveEntries200JSONResponse{Results: []daemonapi.MoveResult{{From: "a", To: "b"}, {From: "c", To: "d", Error: &code}}}, nil
}

func (f *roundTripFixture) GetConsoleLog(_ context.Context, r daemonapi.GetConsoleLogRequestObject) (daemonapi.GetConsoleLogResponseObject, error) {
	f.record("getConsoleLog", r.Params)
	return daemonapi.GetConsoleLog200JSONResponse{Lines: []string{"ready"}}, nil
}

func (f *roundTripFixture) DeleteEntries(_ context.Context, r daemonapi.DeleteEntriesRequestObject) (daemonapi.DeleteEntriesResponseObject, error) {
	f.record("deleteEntries", *r.Body)
	code := string(catalogerrors.FileLimitExceeded)
	return daemonapi.DeleteEntries200JSONResponse{Results: []daemonapi.DeleteResult{{Path: "big", Error: &code, Partial: true, DeletedEntries: 10000}}}, nil
}

func (f *roundTripFixture) CreateDirectory(_ context.Context, r daemonapi.CreateDirectoryRequestObject) (daemonapi.CreateDirectoryResponseObject, error) {
	f.record("createDirectory", *r.Body)
	entry := roundTripEntry("dir")
	entry.Type = daemonapi.EntryTypeDirectory
	return daemonapi.CreateDirectory201JSONResponse(entry), nil
}

func (f *roundTripFixture) ChangeMode(_ context.Context, r daemonapi.ChangeModeRequestObject) (daemonapi.ChangeModeResponseObject, error) {
	f.record("changeMode", *r.Body)
	return daemonapi.ChangeMode200JSONResponse(roundTripEntry("run.sh")), nil
}

func (f *roundTripFixture) CreateArchive(_ context.Context, r daemonapi.CreateArchiveRequestObject) (daemonapi.CreateArchiveResponseObject, error) {
	f.record("createArchive", *r.Body)
	return daemonapi.CreateArchive202JSONResponse(roundTripOperation()), nil
}

func (f *roundTripFixture) ExtractArchive(_ context.Context, r daemonapi.ExtractArchiveRequestObject) (daemonapi.ExtractArchiveResponseObject, error) {
	f.record("extractArchive", *r.Body)
	return daemonapi.ExtractArchive202JSONResponse(roundTripOperation()), nil
}

func (f *roundTripFixture) ListOperations(_ context.Context, r daemonapi.ListOperationsRequestObject) (daemonapi.ListOperationsResponseObject, error) {
	f.record("listOperations", r)
	return daemonapi.ListOperations200JSONResponse{Operations: []daemonapi.FileOperation{roundTripOperation()}}, nil
}

func (f *roundTripFixture) GetOperation(_ context.Context, r daemonapi.GetOperationRequestObject) (daemonapi.GetOperationResponseObject, error) {
	f.record("getOperation", r)
	return daemonapi.GetOperation200JSONResponse(roundTripOperation()), nil
}

func (f *roundTripFixture) CancelOperation(_ context.Context, r daemonapi.CancelOperationRequestObject) (daemonapi.CancelOperationResponseObject, error) {
	f.record("cancelOperation", r)
	retry := 30
	return daemonapi.CancelOperationdefaultApplicationProblemPlusJSONResponse{StatusCode: http.StatusServiceUnavailable,
		Headers: daemonapi.ProblemResponseHeaders{RetryAfter: &retry},
		Body:    daemonapi.Problem{Type: "urn:halvo:problem:authorization_unavailable", Title: "Authorization cannot be confirmed", Status: 503, Code: catalogerrors.AuthorizationUnavailable}}, nil
}

// TASK-0021 AC-2: every File API request and response type survives a round
// trip through the generated strict server: path, query and header
// parameters, JSON, octet-stream (io.Reader) and form bodies, response
// headers and problem responses.
// AC: SPEC-0003 AC-01
func TestDaemonAPIRoundTrip(t *testing.T) {
	fixture := &roundTripFixture{got: map[string]any{}}
	server := httptest.NewServer(daemonapi.Handler(daemonapi.NewStrictHandler(fixture, nil)))
	t.Cleanup(server.Close)
	base := server.URL + "/api/servers/" + roundTripServer + "/fs"
	op := "fop_01m834d12we2e8b2v8d8353hcz"
	jsonBody := func(v any) io.Reader {
		data, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return bytes.NewReader(data)
	}
	ifMatch := `"v1"`
	cases := []struct {
		id, method, url, contentType string
		body                         io.Reader
		header                       map[string]string
		status                       int
		wantRequest                  any
		wantBody                     any // a pointer to a value of the response type, or raw bytes
		wantHeaders                  map[string]string
	}{
		{"listEntries", "GET", base + "/entries?path=world%2Fregion", "", nil, nil, 200,
			daemonapi.ListEntriesRequestObject{ServerId: roundTripServer, Params: daemonapi.ListEntriesParams{Path: "world/region"}},
			&daemonapi.EntryList{Path: "world/region", Entries: []daemonapi.Entry{roundTripEntry("a.txt")}, Truncated: true, Usage: daemonapi.Usage{UsedBytes: 1, QuotaBytes: 2, ReconciledAt: &roundTripTime}}, nil},
		{"readContent", "GET", base + "/content?path=server.properties", "", nil, nil, 200,
			daemonapi.ReadContentRequestObject{ServerId: roundTripServer, Params: daemonapi.ReadContentParams{Path: "server.properties"}},
			[]byte("content"), map[string]string{"Content-Type": "application/octet-stream", "Content-Length": "7", "ETag": `"v1"`, "X-Halvo-File-Mode": "0644", "Last-Modified": "Mon, 23 Nov 2026 12:00:00 GMT"}},
		{"writeContent", "PUT", base + "/content?path=new.txt&mode=create", "application/octet-stream", strings.NewReader("hello"), nil, 201,
			struct {
				Request daemonapi.WriteContentRequestObject
				Body    string
			}{daemonapi.WriteContentRequestObject{ServerId: roundTripServer, Params: daemonapi.WriteContentParams{Path: "new.txt", Mode: daemonapi.WriteContentParamsModeCreate}}, "hello"},
			ptr(roundTripEntry("new.txt")), map[string]string{"ETag": `"v2"`}},
		{"writeContent", "PUT", base + "/content?path=old.txt&mode=replace", "application/octet-stream", strings.NewReader("bye"), map[string]string{"If-Match": ifMatch}, 200,
			struct {
				Request daemonapi.WriteContentRequestObject
				Body    string
			}{daemonapi.WriteContentRequestObject{ServerId: roundTripServer, Params: daemonapi.WriteContentParams{Path: "old.txt", Mode: daemonapi.WriteContentParamsModeReplace, IfMatch: &ifMatch}}, "bye"},
			ptr(roundTripEntry("old.txt")), map[string]string{"ETag": `"v2"`}},
		{"downloadFile", "POST", base + "/download", "application/x-www-form-urlencoded", strings.NewReader(url.Values{"token": {"tok"}, "path": {"a b/ü.txt"}}.Encode()), nil, 200,
			daemonapi.DownloadForm{Token: "tok", Path: "a b/ü.txt"},
			[]byte("bytes"), map[string]string{"Content-Type": "application/octet-stream", "Content-Length": "5", "Content-Disposition": "attachment; filename*=UTF-8''a.txt"}},
		{"moveEntries", "POST", base + "/moves", "application/json", jsonBody(daemonapi.MoveRequest{Items: []daemonapi.MoveItem{{From: "a", To: "b"}, {From: "c", To: "d"}}}), nil, 200,
			daemonapi.MoveRequest{Items: []daemonapi.MoveItem{{From: "a", To: "b"}, {From: "c", To: "d"}}},
			&daemonapi.MoveResults{Results: []daemonapi.MoveResult{{From: "a", To: "b"}, {From: "c", To: "d", Error: ptr("file_exists")}}}, nil},
		{"deleteEntries", "POST", base + "/deletions", "application/json", jsonBody(daemonapi.DeleteRequest{Paths: []string{"big"}}), nil, 200,
			daemonapi.DeleteRequest{Paths: []string{"big"}},
			&daemonapi.DeleteResults{Results: []daemonapi.DeleteResult{{Path: "big", Error: ptr("file_limit_exceeded"), Partial: true, DeletedEntries: 10000}}}, nil},
		{"createDirectory", "POST", base + "/directories", "application/json", jsonBody(daemonapi.DirectoryRequest{Path: "dir"}), nil, 201,
			daemonapi.DirectoryRequest{Path: "dir"},
			ptr(func() daemonapi.Entry { e := roundTripEntry("dir"); e.Type = daemonapi.EntryTypeDirectory; return e }()), nil},
		{"changeMode", "POST", base + "/modes", "application/json", jsonBody(daemonapi.ModeRequest{Path: "run.sh", Mode: "0755"}), nil, 200,
			daemonapi.ModeRequest{Path: "run.sh", Mode: "0755"}, ptr(roundTripEntry("run.sh")), nil},
		{"createArchive", "POST", base + "/archives", "application/json", jsonBody(daemonapi.ArchiveRequest{Paths: []string{"world"}, Destination: "world.zip", Format: daemonapi.ArchiveFormatZip}), nil, 202,
			daemonapi.ArchiveRequest{Paths: []string{"world"}, Destination: "world.zip", Format: daemonapi.ArchiveFormatZip}, ptr(roundTripOperation()), nil},
		{"extractArchive", "POST", base + "/extractions", "application/json", jsonBody(daemonapi.ExtractionRequest{Path: "world.zip", Destination: "restored"}), nil, 202,
			daemonapi.ExtractionRequest{Path: "world.zip", Destination: "restored"}, ptr(roundTripOperation()), nil},
		{"listOperations", "GET", base + "/operations", "", nil, nil, 200,
			daemonapi.ListOperationsRequestObject{ServerId: roundTripServer}, &daemonapi.FileOperationList{Operations: []daemonapi.FileOperation{roundTripOperation()}}, nil},
		{"getOperation", "GET", base + "/operations/" + op, "", nil, nil, 200,
			daemonapi.GetOperationRequestObject{ServerId: roundTripServer, OperationId: op}, ptr(roundTripOperation()), nil},
		{"cancelOperation", "POST", base + "/operations/" + op + "/cancel", "", nil, nil, 503,
			daemonapi.CancelOperationRequestObject{ServerId: roundTripServer, OperationId: op},
			&daemonapi.Problem{Type: "urn:halvo:problem:authorization_unavailable", Title: "Authorization cannot be confirmed", Status: 503, Code: catalogerrors.AuthorizationUnavailable},
			map[string]string{"Content-Type": "application/problem+json", "Retry-After": "30"}},
	}
	seen := map[string]bool{}
	for _, c := range cases {
		seen[c.id] = true
		req, err := http.NewRequestWithContext(t.Context(), c.method, c.url, c.body)
		if err != nil {
			t.Fatal(err)
		}
		if c.contentType != "" {
			req.Header.Set("Content-Type", c.contentType)
		}
		for k, v := range c.header {
			req.Header.Set(k, v)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != c.status {
			t.Errorf("%s: status %d (%s), want %d", c.id, res.StatusCode, data, c.status)
			continue
		}
		if got := fixture.got[c.id]; !reflect.DeepEqual(got, c.wantRequest) {
			t.Errorf("%s: request = %#v, want %#v", c.id, got, c.wantRequest)
		}
		if raw, ok := c.wantBody.([]byte); ok {
			if !bytes.Equal(data, raw) {
				t.Errorf("%s: body = %q, want %q", c.id, data, raw)
			}
		} else {
			got := reflect.New(reflect.TypeOf(c.wantBody).Elem()).Interface()
			if err := json.Unmarshal(data, got); err != nil {
				t.Fatalf("%s: %v (%s)", c.id, err, data)
			}
			if !reflect.DeepEqual(got, c.wantBody) {
				t.Errorf("%s: response = %+v, want %+v", c.id, got, c.wantBody)
			}
		}
		for k, v := range c.wantHeaders {
			if got := res.Header.Get(k); got != v {
				t.Errorf("%s: header %s = %q, want %q", c.id, k, got, v)
			}
		}
	}
	if len(seen) != 13 {
		t.Fatalf("round trip covers %d of 13 operations", len(seen))
	}
}

func ptr[T any](v T) *T { return &v }

func (f *roundTripFixture) DownloadBackup(_ context.Context, r daemonapi.DownloadBackupRequestObject) (daemonapi.DownloadBackupResponseObject, error) {
	f.record("downloadBackup", r)
	return daemonapi.DownloadBackup200ApplicationgzipResponse{Body: strings.NewReader("gzip"), ContentLength: 4}, nil
}

// StreamTransfer records the SPEC-0011 transfer stream request (TASK-0103,
// D47(2)): the path and the raw, framed body.
func (f *roundTripFixture) StreamTransfer(_ context.Context, r daemonapi.StreamTransferRequestObject) (daemonapi.StreamTransferResponseObject, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	f.record("streamTransfer", struct {
		Request daemonapi.StreamTransferRequestObject
		Body    string
	}{daemonapi.StreamTransferRequestObject{TransferId: r.TransferId}, string(body)})
	return daemonapi.StreamTransfer204Response{}, nil
}
