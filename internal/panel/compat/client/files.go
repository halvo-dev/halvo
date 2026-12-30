package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/halvo/halvo/gen/compat"
	"github.com/halvo/halvo/gen/daemonapi"
	apierrors "github.com/halvo/halvo/gen/errors"
	"github.com/halvo/halvo/gen/permissions"
	"github.com/halvo/halvo/internal/panel/compat/core"
	"github.com/halvo/halvo/internal/panel/compat/datapath"
	"github.com/halvo/halvo/internal/panel/linktokens"
	"github.com/halvo/halvo/internal/panel/platform/problem"
	"github.com/halvo/halvo/internal/shared/strictjson"
)

// The files of a server are on its node, and only the node knows and checks
// them: the panel puts the texts of a request together to a path and passes it
// on, with every space and line break that a client sent. It never cleans one,
// and never decides with one (S-12).

const (
	serverRoot = "." // the directory of a server in the File API
	// maxEntries is the longest list that a node answers, maxFile the largest
	// file that it reads or writes for an editor, and maxBatch how many files
	// one request names.
	maxEntries = 5000
	maxFile    = 4 << 20
	maxBatch   = 100
)

// nodePath is the path of name in directory for the File API. The clients
// write every path from the root of the server and mostly with a leading
// slash; the node takes none. What else a path must not have, such as "..",
// the node refuses.
func nodePath(directory, name string) string {
	directory, name = strings.Trim(directory, "/"), strings.Trim(name, "/")
	switch {
	case directory == "" || directory == serverRoot:
		directory = name
	case name != "":
		directory += "/" + name
	}
	if directory == "" {
		return serverRoot
	}
	return directory
}

// nodePaths are the paths of names in directory.
func nodePaths(directory string, names []string) []string {
	out := make([]string, 0, len(names))
	for _, name := range names {
		out = append(out, nodePath(directory, name))
	}
	return out
}

// text is a parameter of the query, empty if it was not sent.
func text(call *core.Call, name string) string {
	value, _ := call.Query.Text(name)
	return value
}

// named refuses a name that is empty: it would mean the directory that it is
// in, and a deletion of it would take everything there. A name that is not
// there or is no text has its error from core.Decode.
func named(field string, name compat.Optional[string]) []core.Invalid {
	if text, ok := name.Get(); ok && strings.Trim(text, "/") == "" {
		return []core.Invalid{{Field: field, Rule: "required", Detail: "The " + field + " field is required."}}
	}
	return nil
}

// batch refuses a list of files that is empty, longer than a node takes or
// has a file without a name. names are those of the i-th file by their field.
func batch[T any](list compat.Optional[[]T], names func(T) map[string]compat.Optional[string]) []core.Invalid {
	files, ok := list.Get()
	if !ok {
		return nil // core.Decode says why
	}
	if len(files) < 1 || len(files) > maxBatch {
		return []core.Invalid{{Field: "files", Rule: "max", Detail: "The files must have between 1 and " + strconv.Itoa(maxBatch) + " items."}}
	}
	var out []core.Invalid
	for i, f := range files {
		for _, field := range slices.Sorted(maps.Keys(names(f))) {
			out = append(out, named("files."+strconv.Itoa(i)+field, names(f)[field])...)
		}
	}
	return out
}

// plain are the names of a list that has nothing else.
func plain(name string) map[string]compat.Optional[string] {
	return map[string]compat.Optional[string]{"": {Set: true, Value: name}}
}

// ListFiles is C28, GET /api/client/servers/{server}/files/list. A directory
// with more entries than a node lists is an error: the clients would take the
// part for the whole.
func (h *Handler) ListFiles(ctx context.Context, call *core.Call) (core.Reply, error) {
	out := compat.FileObjectList{Data: []compat.FileObjectItem{}}
	truncated, err := h.entries(ctx, call, nodePath(text(call, "directory"), ""), func(e daemonapi.Entry) error {
		if len(out.Data) == maxEntries {
			return fmt.Errorf("compat: a node listed more than %d entries", maxEntries)
		}
		item, err := fileItem(e)
		out.Data = append(out.Data, item)
		return err
	})
	if err == nil && truncated {
		err = core.Fail(problem.New(apierrors.BadRequest, ""), compat.ConditionListTooLarge, compat.ErrorValues{})
	}
	if err != nil {
		return core.Reply{}, fileRefused(err, map[string]string{"path": "directory"})
	}
	return core.Reply{Body: out}, nil
}

// entries gives use the entries of a directory and reports whether there are
// more.
func (h *Handler) entries(ctx context.Context, call *core.Call, directory string, use func(daemonapi.Entry) error) (truncated bool, err error) {
	answer, err := h.files.Do(ctx, call.Subject, call.Server.ID, datapath.Call{Operation: "listEntries", Query: url.Values{"path": {directory}}, Limit: datapath.MaxAnswer})
	if err != nil {
		return false, err
	}
	others, err := datapath.Each(answer, "entries", func(e nodeEntry) error {
		entry, err := e.whole()
		if err != nil {
			return err
		}
		return use(entry)
	})
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(others["truncated"], &truncated); err != nil {
		return false, errors.New("compat: a node did not say whether a list is whole")
	}
	return truncated, nil
}

// ReadFile is C29, GET /api/client/servers/{server}/files/contents.
func (h *Handler) ReadFile(ctx context.Context, call *core.Call) (core.Reply, error) {
	answer, err := h.files.Do(ctx, call.Subject, call.Server.ID, datapath.Call{Operation: "readContent", Query: url.Values{"path": {nodePath("", text(call, "file"))}}, Limit: maxFile})
	if err != nil {
		return core.Reply{}, fileRefused(err, map[string]string{"path": "file"})
	}
	if answer.Length < 0 {
		_ = answer.Close()
		return core.Reply{}, errors.New("compat: a node did not say how long a file is")
	}
	return core.Reply{Raw: &core.Raw{MediaType: mimeText, Length: answer.Length, Body: answer}}, nil
}

// CreateFileDownload is C30, GET /api/client/servers/{server}/files/download.
func (h *Handler) CreateFileDownload(ctx context.Context, call *core.Call) (core.Reply, error) {
	reply, err := h.link(ctx, call, linktokens.Target{Operation: linktokens.FileDownload, Path: nodePath("", text(call, "file"))})
	return reply, fileRefused(err, map[string]string{"path": "file"})
}

// CreateFileUpload is C40, GET /api/client/servers/{server}/files/upload: a
// link for the whole server, to which a client adds the directory.
func (h *Handler) CreateFileUpload(ctx context.Context, call *core.Call) (core.Reply, error) {
	return h.link(ctx, call, linktokens.Target{Operation: linktokens.FileUpload, Path: serverRoot})
}

// RenameFiles is C31, PUT /api/client/servers/{server}/files/rename.
func (h *Handler) RenameFiles(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode(call, func(in compat.FilesRenameRequest) []core.Invalid {
		return batch(in.Files, func(f compat.FileRename) map[string]compat.Optional[string] {
			return map[string]compat.Optional[string]{".from": f.From, ".to": f.To}
		})
	})
	if err != nil {
		return core.Reply{}, err
	}
	var body daemonapi.MoveRequest
	for _, f := range in.Files.Value {
		body.Items = append(body.Items, daemonapi.MoveItem{From: nodePath(in.Root.Value, f.From.Value), To: nodePath(in.Root.Value, f.To.Value)})
	}
	return core.Reply{}, h.changeEach(ctx, call, datapath.Call{Operation: "moveEntries", Body: body}, "items", len(body.Items))
}

// DeleteFiles is C36, POST /api/client/servers/{server}/files/delete.
func (h *Handler) DeleteFiles(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode(call, func(in compat.FilesDeleteRequest) []core.Invalid { return batch(in.Files, plain) })
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{}, h.changeEach(ctx, call, datapath.Call{Operation: "deleteEntries", Body: daemonapi.DeleteRequest{Paths: nodePaths(in.Root.Value, in.Files.Value)}}, "paths", len(in.Files.Value))
}

// changeEach sends a call about files, of the member list. The node answers for
// each of them, and the clients know only one answer: the first error is that
// of the request. The other files are changed nevertheless. A file that the
// node says nothing about is an error too.
func (h *Handler) changeEach(ctx context.Context, call *core.Call, change datapath.Call, list string, files int) error {
	fields := map[string]string{list: "files"}
	answer, err := h.files.Do(ctx, call.Subject, call.Server.ID, change)
	if err != nil {
		return fileRefused(err, fields)
	}
	var first error
	n := 0
	_, err = datapath.Each(answer, "results", func(result struct {
		Error   compat.Optional[daemonapi.ItemError] `json:"error"`
		Partial bool                                 `json:"partial"`
	}) error {
		// Only a null says that it went well: a missing error is one.
		if first == nil && (!result.Error.Null || result.Partial) {
			var reason *daemonapi.ItemError
			if code, ok := result.Error.Get(); ok {
				reason = &code
			}
			first = nodeError(reason, "/files/"+strconv.Itoa(n))
		}
		n++
		return nil
	})
	if err == nil && n != files {
		err = fmt.Errorf("compat: a node answered for %d of %d files", n, files)
	}
	return errors.Join(err, first)
}

// nodeError is the native error for a reason that a node gave in an answer to
// a call that it carried out. pointer names what was refused.
func nodeError(reason *daemonapi.ItemError, pointer string) error {
	if reason == nil {
		return problem.New(apierrors.Internal, "compat: a node gave no reason")
	}
	code := apierrors.Code(*reason)
	if _, ok := apierrors.Describe(code); !ok {
		return problem.New(apierrors.Internal, "compat: a node gave no known reason")
	}
	if code == apierrors.ValidationFailed {
		return &datapath.Refusal{Err: problem.Validation(problem.Field(pointer, code))}
	}
	return &datapath.Refusal{Err: problem.New(code, "")}
}

// change sends a call whose answer the clients do not see.
func (h *Handler) change(ctx context.Context, call *core.Call, change datapath.Call, fields map[string]string) error {
	answer, err := h.files.Do(ctx, call.Subject, call.Server.ID, change)
	if err != nil {
		return fileRefused(err, fields)
	}
	return answer.Close()
}

// CopyFile is C32, POST /api/client/servers/{server}/files/copy.
func (h *Handler) CopyFile(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode(call, func(in compat.FileCopyRequest) []core.Invalid { return named("location", in.Location) })
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{}, h.change(ctx, call, datapath.Call{Operation: "copyFile", Body: daemonapi.CopyRequest{Path: nodePath("", in.Location.Value)}}, map[string]string{"path": "location"})
}

// CreateFolder is C37, POST /api/client/servers/{server}/files/create-folder.
func (h *Handler) CreateFolder(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode(call, func(in compat.FolderRequest) []core.Invalid { return named("name", in.Name) })
	if err != nil {
		return core.Reply{}, err
	}
	return core.Reply{}, h.change(ctx, call, datapath.Call{Operation: "createDirectory", Body: daemonapi.DirectoryRequest{Path: nodePath(in.Root.Value, in.Name.Value)}}, map[string]string{"path": "name"})
}

// ChangeFileModes is C38, POST /api/client/servers/{server}/files/chmod. The
// node takes one file at a time; the first error ends the request. No mode is
// left for the node to refuse then, when it has changed the files before.
func (h *Handler) ChangeFileModes(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode(call, func(in compat.FilesModeRequest) []core.Invalid {
		out := batch(in.Files, func(f compat.FileMode) map[string]compat.Optional[string] {
			return map[string]compat.Optional[string]{".file": f.File}
		})
		for i, f := range in.Files.Value {
			// Setuid, setgid and sticky, which no node takes. core.Decode has
			// refused what is no mode.
			if mode := f.Mode.Value; len(mode) == 4 && mode[0] != '0' {
				out = append(out, invalid("files."+strconv.Itoa(i)+".mode")...)
			}
		}
		return out
	})
	if err != nil {
		return core.Reply{}, err
	}
	for i, f := range in.Files.Value {
		field := "files." + strconv.Itoa(i)
		if err := h.change(ctx, call, datapath.Call{Operation: "changeMode", Body: daemonapi.ModeRequest{Path: nodePath(in.Root.Value, f.File.Value), Mode: f.Mode.Value}},
			map[string]string{"path": field + ".file", "mode": field + ".mode"}); err != nil {
			return core.Reply{}, err
		}
	}
	return core.Reply{}, nil
}

// WriteFile is C33, POST /api/client/servers/{server}/files/write. Natively a
// new file and a changed one are two permissions and two calls. The clients do
// not say which one they mean, so the node decides whether the file is there.
func (h *Handler) WriteFile(ctx context.Context, call *core.Call) (core.Reply, error) {
	update, err := h.may(ctx, call, permissions.ServerFilesUpdate)
	if err != nil {
		return core.Reply{}, err
	}
	create, err := h.may(ctx, call, permissions.ServerFilesCreate)
	if err != nil {
		return core.Reply{}, err
	}
	if !update && !create {
		return core.Reply{}, problem.New(apierrors.Forbidden, "")
	}
	content, err := io.ReadAll(call.RawBody)
	if err != nil {
		return core.Reply{}, err
	}
	write := func(mode daemonapi.WriteMode) error {
		return h.change(ctx, call, datapath.Call{
			Operation: "writeContent", Query: url.Values{"path": {nodePath("", text(call, "file"))}, "mode": {string(mode)}},
			Content: bytes.NewReader(content), Length: int64(len(content)),
		}, map[string]string{"path": "file"})
	}
	if update {
		err = write(daemonapi.WriteModeReplace)
		if problem.CodeOf(err) != apierrors.NotFound {
			return core.Reply{}, err
		}
	}
	if create {
		err = write(daemonapi.WriteModeCreate)
		if update || problem.CodeOf(err) != apierrors.FileExists {
			return core.Reply{}, err
		}
	}
	// The other permission would be needed.
	return core.Reply{}, problem.New(apierrors.Forbidden, "")
}

// may reports whether the key has a permission on the server of the call.
func (h *Handler) may(ctx context.Context, call *core.Call, p permissions.Permission) (bool, error) {
	err := call.Require(ctx, p)
	if problem.CodeOf(err) == apierrors.Forbidden {
		return false, nil
	}
	return err == nil, err
}

// archiveFormats are the formats of the node by the extensions that Pelican
// knows. Without one it is defaultExtension.
var archiveFormats = map[string]daemonapi.ArchiveFormat{
	"zip": daemonapi.ArchiveFormatZip, "tgz": daemonapi.ArchiveFormatTarGz, defaultExtension: daemonapi.ArchiveFormatTarGz,
	"txz": daemonapi.ArchiveFormatTarXz, "tar.xz": daemonapi.ArchiveFormatTarXz, "tbz2": daemonapi.ArchiveFormatTarBz2, "tar.bz2": daemonapi.ArchiveFormatTarBz2,
}

const defaultExtension = "tar.gz"

// CompressFiles is C34, POST /api/client/servers/{server}/files/compress. The
// answer names the archive. Its size is 0 for a key that may not list files.
func (h *Handler) CompressFiles(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode(call, func(in compat.FilesCompressRequest) []core.Invalid { return batch(in.Files, plain) })
	if err != nil {
		return core.Reply{}, err
	}
	now := h.Clock.Now().UTC()
	name, extension := "archive-"+now.Format("2006-01-02T150405Z"), defaultExtension
	if text, ok := in.Name.Get(); ok && text != "" {
		name = text
	}
	if text, ok := in.Extension.Get(); ok && text != "" {
		extension = text
	}
	name += "." + extension
	_, err = h.files.Archive(ctx, call.Subject, call.Server.ID, datapath.Call{Operation: "createArchive", Body: daemonapi.ArchiveRequest{
		Paths: nodePaths(in.Root.Value, in.Files.Value), Destination: nodePath(in.Root.Value, name), Format: archiveFormats[extension],
	}})
	if err != nil {
		return core.Reply{}, fileRefused(err, map[string]string{"paths": "files", "destination": "name", "format": "extension"})
	}
	entry, err := h.archiveEntry(ctx, call, nodePath(in.Root.Value, ""), daemonapi.Entry{Name: name, Mode: "0644", Type: daemonapi.EntryTypeFile, ModifiedAt: now})
	if err != nil {
		return core.Reply{}, err
	}
	item, err := fileItem(entry)
	if call.Dialect == compat.Pterodactyl && archiveFormats[extension] == daemonapi.ArchiveFormatTarGz {
		item.Attributes.Mimetype = "application/tar+gzip" // as recorded; Pelican names the common type
	}
	return core.Reply{Body: item}, err
}

// errFound ends a list at the entry that was looked for.
var errFound = errors.New("compat: found")

// archiveEntry returns the entry of a new archive if the key may see it, else
// what is known without a look. The archive is made: a list that fails now is
// no error of the request.
func (h *Handler) archiveEntry(ctx context.Context, call *core.Call, directory string, known daemonapi.Entry) (daemonapi.Entry, error) {
	if ok, err := h.may(ctx, call, permissions.ServerFilesRead); err != nil || !ok {
		return known, err
	}
	found := known
	_, err := h.entries(ctx, call, directory, func(e daemonapi.Entry) error {
		if e.Name != known.Name {
			return nil
		}
		found = e
		return errFound
	})
	if err != nil && !errors.Is(err, errFound) {
		h.Logger.WarnContext(ctx, "compat: the size of a new archive is not known", "server_id", call.Server.ID, "error", err)
	}
	return found, nil
}

// DecompressFile is C35, POST /api/client/servers/{server}/files/decompress:
// into the directory itself, over the files that are there.
func (h *Handler) DecompressFile(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode(call, func(in compat.FileDecompressRequest) []core.Invalid { return named("file", in.File) })
	if err != nil {
		return core.Reply{}, err
	}
	_, err = h.files.Archive(ctx, call.Subject, call.Server.ID, datapath.Call{Operation: "extractArchive", Body: daemonapi.ExtractionRequest{
		Path: nodePath(in.Root.Value, in.File.Value), Destination: nodePath(in.Root.Value, ""), Mode: new(daemonapi.ExtractionModeMerge),
	}})
	return core.Reply{}, fileRefused(err, map[string]string{"path": "file", "destination": "root"})
}

// PullFile is C39, POST /api/client/servers/{server}/files/pull. In the
// foreground the node waits for the end, up to 30 seconds; the pull goes on
// after that, and the client learns it with operation_pending.
func (h *Handler) PullFile(ctx context.Context, call *core.Call) (core.Reply, error) {
	in, err := core.Decode[compat.FilePullRequest](call)
	if err != nil {
		return core.Reply{}, err
	}
	body := daemonapi.PullRequest{Url: in.URL.Value, Directory: nodePath(in.Directory.Value, ""), UseHeaderName: in.UseHeader.Value, Foreground: in.Foreground.Value}
	if name, ok := in.Filename.Get(); ok && name != "" {
		body.Filename = &name
	}
	answer, err := h.files.Do(ctx, call.Subject, call.Server.ID, datapath.Call{Operation: "createPull", Body: body})
	if body.Foreground && problem.CodeOf(err) == apierrors.FileOperationTimeout {
		// The call ends as late as the wait of the node.
		err = problem.New(apierrors.OperationPending, "")
	}
	if err != nil {
		return core.Reply{}, fileRefused(err, nil)
	}
	raw, err := io.ReadAll(answer)
	_ = answer.Close()
	if err != nil || !body.Foreground {
		return core.Reply{}, err
	}
	var pull daemonapi.FileOperation
	if strictjson.Check(raw, strictjson.Limits{MaxDepth: maxPullDepth}) != nil || json.Unmarshal(raw, &pull) != nil {
		return core.Reply{}, errors.New("compat: the answer to a pull is not what the contract says")
	}
	switch pull.State {
	case daemonapi.FileOperationSucceeded:
		return core.Reply{}, nil
	case daemonapi.FileOperationCanceled:
		return core.Reply{}, problem.New(apierrors.OperationCanceled, "")
	case daemonapi.FileOperationFailed:
		return core.Reply{}, fileRefused(nodeError(pull.ErrorType, "/url"), nil)
	case daemonapi.FileOperationQueued, daemonapi.FileOperationRunning, daemonapi.FileOperationCleaning:
		return core.Reply{}, problem.New(apierrors.OperationPending, "")
	default:
		return core.Reply{}, errors.New("compat: a node gave no known state of a pull")
	}
}

const maxPullDepth = 8

// fileRefused gives a refusal of the node the fields of the request. names has
// them by the first segment of the pointer that the node named; the rest of
// the pointer, such as the place in a list, stays.
func fileRefused(err error, names map[string]string) error {
	var p *problem.Error
	if problem.CodeOf(err) != apierrors.ValidationFailed || !errors.As(err, &p) {
		return err
	}
	fields := map[string]string{}
	for _, f := range p.Fields {
		first, rest, more := strings.Cut(strings.TrimPrefix(f.Pointer, "/"), "/")
		if name, ok := names[first]; ok {
			first = name
		}
		if more {
			first += "." + strings.ReplaceAll(rest, "/", ".")
		}
		fields[f.Pointer] = first
	}
	return core.RefuseField(err, fields)
}
