package link

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"connectrpc.com/connect/v2"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"

	apierrors "github.com/halvo/halvo/gen/errors"
	daemonv1 "github.com/halvo/halvo/gen/proto/halvo/daemon/v1"
	"github.com/halvo/halvo/internal/daemon/enroll"
	"github.com/halvo/halvo/internal/shared/ids"
)

// What the panel of 1.0.0-beta.1 answers to a Hello with a version it does not
// know, word for word.
const refusedByBeta1 = "contract_version v1.11 or v1.10 required; update the daemon"

//go:embed testdata/node_link_1.0.0-beta.1.txt
var beta1Contract string

// beta1 is that contract: "message <name>" and "enum <name>" with their numbers.
func beta1(t *testing.T) map[string][]int {
	t.Helper()
	known := map[string][]int{}
	for line := range strings.Lines(beta1Contract) {
		words := strings.Fields(line)
		if words[0] == "#" {
			continue
		}
		numbers := []int{}
		for _, w := range words[2:] {
			n, err := strconv.Atoi(w)
			if err != nil {
				t.Fatal(line, err)
			}
			numbers = append(numbers, n)
		}
		known[words[0]+" "+words[1]] = numbers
	}
	if len(known) < 100 {
		t.Fatalf("%d entries", len(known))
	}
	return known
}

//go:embed testdata/error_codes_1.0.0-beta.1.txt
var beta1Codes string

// knownToBeta1 reports whether the catalog of beta.1 has an error code.
func knownToBeta1(code string) bool {
	for line := range strings.Lines(beta1Codes) {
		if !strings.HasPrefix(line, "#") && slices.Contains(strings.Fields(line), code) {
			return true
		}
	}
	return false
}

func localName(d protoreflect.Descriptor) string {
	return strings.TrimPrefix(string(d.FullName()), "halvo.daemon.v1.")
}

// unknownToBeta1 lists the fields, enum values and error codes of a message that
// the panel of beta.1 does not know. It looks at the content, not at what could be in it.
func unknownToBeta1(known map[string][]int, m protoreflect.Message) (unknown []string) {
	if m.Descriptor().ParentFile().Package() != "halvo.daemon.v1" { // a timestamp
		return nil
	}
	name := localName(m.Descriptor())
	one := func(fd protoreflect.FieldDescriptor, v protoreflect.Value) {
		switch {
		case fd.Message() != nil:
			unknown = append(unknown, unknownToBeta1(known, v.Message())...)
		case fd.Enum() != nil && !slices.Contains(known["enum "+localName(fd.Enum())], int(v.Enum())):
			unknown = append(unknown, fmt.Sprintf("%s.%s=%d", name, fd.Name(), v.Enum()))
		case fd.Name() == "error_code" && !knownToBeta1(v.String()):
			unknown = append(unknown, fmt.Sprintf("%s.%s=%s", name, fd.Name(), v))
		}
	}
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		switch {
		case !slices.Contains(known["message "+name], int(fd.Number())):
			unknown = append(unknown, name+"."+string(fd.Name()))
		case fd.IsMap():
			v.Map().Range(func(_ protoreflect.MapKey, v protoreflect.Value) bool { one(fd.MapValue(), v); return true })
		case fd.IsList():
			for i := range v.List().Len() {
				one(fd, v.List().Get(i))
			}
		default:
			one(fd, v)
		}
		return true
	})
	slices.Sort(unknown)
	return unknown
}

// filled sets every field of a message: enums to their newest value, error codes
// to a new one, oneofs to the member with the index choice.
func filled(m protoreflect.Message, choice, depth int) {
	scalar := func(fd protoreflect.FieldDescriptor) protoreflect.Value {
		switch fd.Kind() {
		case protoreflect.BoolKind:
			return protoreflect.ValueOfBool(true)
		case protoreflect.EnumKind:
			values := fd.Enum().Values()
			return protoreflect.ValueOfEnum(values.Get(values.Len() - 1).Number())
		case protoreflect.Int32Kind:
			return protoreflect.ValueOfInt32(1)
		case protoreflect.Uint32Kind:
			return protoreflect.ValueOfUint32(1)
		case protoreflect.Int64Kind:
			return protoreflect.ValueOfInt64(1)
		case protoreflect.Uint64Kind:
			return protoreflect.ValueOfUint64(1)
		case protoreflect.DoubleKind:
			return protoreflect.ValueOfFloat64(1)
		case protoreflect.StringKind:
			if fd.Name() == "error_code" {
				return protoreflect.ValueOfString(string(apierrors.NetworkModeUnavailable))
			}
			return protoreflect.ValueOfString("x")
		case protoreflect.BytesKind:
			return protoreflect.ValueOfBytes([]byte("x"))
		}
		panic(fd.FullName())
	}
	fields := m.Descriptor().Fields()
	for i := range fields.Len() {
		fd := fields.Get(i)
		if o := fd.ContainingOneof(); o != nil && !o.IsSynthetic() && o.Fields().Get(choice%o.Fields().Len()) != fd {
			continue
		}
		if fd.Message() != nil && !fd.IsMap() && depth == 0 {
			continue
		}
		switch {
		case fd.IsMap():
			v := m.NewField(fd)
			if fd.MapValue().Message() == nil {
				v.Map().Set(scalar(fd.MapKey()).MapKey(), scalar(fd.MapValue()))
				m.Set(fd, v)
			} else if depth > 0 {
				filled(v.Map().Mutable(scalar(fd.MapKey()).MapKey()).Message(), choice, depth-1)
				m.Set(fd, v)
			}
		case fd.IsList():
			v := m.NewField(fd)
			if fd.Message() != nil {
				filled(v.List().AppendMutable().Message(), choice, depth-1)
			} else {
				v.List().Append(scalar(fd))
			}
			m.Set(fd, v)
		case fd.Message() != nil:
			filled(m.Mutable(fd).Message(), choice, depth-1)
		default:
			m.Set(fd, scalar(fd))
		}
	}
}

// reachable are the messages below the roots.
func reachable(roots ...protoreflect.MessageDescriptor) map[protoreflect.FullName]protoreflect.MessageDescriptor {
	found := map[protoreflect.FullName]protoreflect.MessageDescriptor{}
	for len(roots) > 0 {
		d := roots[0]
		roots = roots[1:]
		if found[d.FullName()] != nil || d.ParentFile().Package() != "halvo.daemon.v1" {
			continue
		}
		found[d.FullName()] = d
		for i := range d.Fields().Len() {
			if m := d.Fields().Get(i).Message(); m != nil {
				roots = append(roots, m)
			}
		}
	}
	return found
}

// The list of what an older panel must not get is complete: it is the contract
// of today without that of beta.1, for all that a daemon sends. A request of its
// own has nothing new, because only the Hello and the stream are filtered.
//
// Task: TASK-0674 AC-02
func TestNothingNewIsMissingFromTheList(t *testing.T) {
	known := beta1(t)
	hello, stream := (&daemonv1.HelloRequest{}).ProtoReflect().Descriptor(), (&daemonv1.ConnectRequest{}).ProtoReflect().Descriptor()
	want := map[protoreflect.FullName][]protoreflect.FieldNumber{}
	var values []string
	for name, d := range reachable(hello, stream) {
		numbers, exists := known["message "+localName(d)]
		if !exists {
			continue // only behind a field that is new itself
		}
		for i := range d.Fields().Len() {
			fd := d.Fields().Get(i)
			if !slices.Contains(numbers, int(fd.Number())) {
				want[name] = append(want[name], fd.Number())
				continue
			}
			if fd.Enum() == nil || fd.Enum().ParentFile().Package() != "halvo.daemon.v1" {
				continue
			}
			for j := range fd.Enum().Values().Len() {
				if v := fd.Enum().Values().Get(j); !slices.Contains(known["enum "+localName(fd.Enum())], int(v.Number())) {
					values = append(values, string(v.Name()))
				}
			}
		}
		slices.Sort(want[name])
	}
	if !maps.EqualFunc(want, sinceV113, slices.Equal) {
		t.Errorf("new fields %v\nin the list %v", want, sinceV113)
	}
	slices.Sort(values)
	if values = slices.Compact(values); !slices.Equal(values, []string{"EXIT_REASON_PORT_CONFLICT"}) {
		t.Errorf("new values %v", values)
	}
	methods := daemonv1.File_halvo_daemon_v1_node_link_proto.Services().ByName("NodeLink").Methods()
	for i := range methods.Len() {
		input := methods.Get(i).Input()
		if input == hello || input == stream || methods.Get(i).Name() == "Enroll" { // enrolls only with a panel that names its version
			continue
		}
		for _, d := range reachable(input) {
			for j := range d.Fields().Len() {
				if fd := d.Fields().Get(j); !slices.Contains(known["message "+localName(d)], int(fd.Number())) {
					t.Errorf("%s: %s is new, and nothing takes it out for an older panel", methods.Get(i).Name(), fd.FullName())
				}
			}
		}
	}
}

// The list of the codes is complete, too: it is the catalog of today without
// that of beta.1.
//
// Task: TASK-0674 AC-02
func TestNoNewErrorCodeIsMissingFromTheList(t *testing.T) {
	var want []apierrors.Code
	for _, code := range apierrors.All() {
		if !knownToBeta1(string(code)) {
			want = append(want, code)
		}
	}
	slices.Sort(want)
	if got := slices.Sorted(slices.Values(codesSinceV113)); !slices.Equal(got, want) {
		t.Errorf("new codes %v\nin the list %v", want, got)
	}
	if !knownToBeta1(string(apierrors.RuntimeFailed)) {
		t.Error("the general code is new itself")
	}
}

// A result with a new code reaches an older panel as a general failure, on the
// stream and in the Hello that repeats it; one with a known code is not touched.
//
// Task: TASK-0674 AC-02
func TestAnOlderPanelGetsAGeneralErrorCode(t *testing.T) {
	results := func(contract string, code apierrors.Code) []string {
		result := &daemonv1.CommandResult{CommandId: ids.New(ids.Command), Outcome: daemonv1.CommandOutcome_COMMAND_OUTCOME_FAILED, ErrorCode: string(code)}
		hello, _ := toPanel(&daemonv1.HelloRequest{
			Commands:   []*daemonv1.CommandStatus{{CommandId: result.GetCommandId(), Result: result}},
			Migrations: []*daemonv1.MigrationStatus{{Phase: daemonv1.MigrationPhase_MIGRATION_PHASE_FAILED, ErrorCode: string(code)}},
		}, contract)
		stream, ok := toPanel(&daemonv1.ConnectRequest{Msg: &daemonv1.ConnectRequest_CommandResult{CommandResult: result}}, contract)
		if !ok || stream.GetCommandResult().GetCommandId() != result.GetCommandId() || hello.GetCommands()[0].GetResult().GetOutcome() != result.GetOutcome() {
			t.Errorf("%s: sent %v and %v", code, hello, stream)
		}
		return []string{hello.GetCommands()[0].GetResult().GetErrorCode(), hello.GetMigrations()[0].GetErrorCode(), stream.GetCommandResult().GetErrorCode()}
	}
	for _, code := range apierrors.All() {
		want := string(code)
		if !knownToBeta1(want) {
			want = "runtime_failed"
		}
		if got := results(enroll.PreviousContractVersion, code); !slices.Equal(got, []string{want, want, want}) {
			t.Errorf("%s: an older panel gets %v, want %s", code, got, want)
		}
		if got := results(enroll.ContractVersion, code); !slices.Equal(got, []string{string(code), string(code), string(code)}) {
			t.Errorf("%s: a panel of today gets %v", code, got)
		}
	}
}

// Task: TASK-0674 AC-02
func TestAnOlderPanelGetsNothingNew(t *testing.T) {
	known := beta1(t)
	hello := &daemonv1.HelloRequest{}
	messages := []proto.Message{hello}
	filled(hello.ProtoReflect(), 0, 8)
	members := (&daemonv1.ConnectRequest{}).ProtoReflect().Descriptor().Oneofs().ByName("msg").Fields()
	for i := range members.Len() {
		for choice := range 12 { // the oneofs further down
			m := (&daemonv1.ConnectRequest{}).ProtoReflect()
			filled(m.Mutable(members.Get(i)).Message(), choice, 8)
			messages = append(messages, m.Interface())
		}
	}
	changed := 0
	for _, m := range messages {
		before := proto.CloneOf(m)
		out, ok := toPanel(m, enroll.PreviousContractVersion)
		if !proto.Equal(m, before) {
			t.Fatalf("the original changed: %v", m)
		}
		if unknown := unknownToBeta1(known, out.ProtoReflect()); len(unknown) > 0 {
			t.Errorf("sent %v", unknown)
		}
		if added := unknownToBeta1(known, m.ProtoReflect()); len(added) == 0 != proto.Equal(out, m) {
			t.Errorf("new %v, sent %v of %v", added, out, m)
		} else if len(added) > 0 {
			changed++
		}
		request, isRequest := m.(*daemonv1.ConnectRequest)
		if chunk := isRequest && request.GetDiagnosticsChunk() != nil; ok == chunk {
			t.Errorf("sent=%v: %v", ok, m)
		}
		if same, ok := toPanel(m, enroll.ContractVersion); same != m || !ok {
			t.Errorf("a panel of today does not get the message itself: %v", same)
		}
	}
	if changed < 5 {
		t.Errorf("%d messages had something new", changed)
	}
}

// remoteError is an answer of the panel.
func remoteError(code connect.Code, text string) error {
	return connect.NewError(code, text).WithRemote()
}

// oldPanel makes the panel of the harness one that knows v1.12 only, as long as
// old returns true, and returns the Hellos in the order they came.
func oldPanel(h *linkHarness, old func() bool) (hellos func() []*daemonv1.HelloRequest) {
	accept := h.hello
	var seen []*daemonv1.HelloRequest
	h.hello = func(r *daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
		h.mu.Lock()
		seen = append(seen, r)
		h.mu.Unlock()
		if old() && r.GetContractVersion() != "v1.12" {
			return nil, remoteError(connect.CodeFailedPrecondition, refusedByBeta1)
		}
		return accept(r)
	}
	return func() []*daemonv1.HelloRequest {
		h.mu.Lock()
		defer h.mu.Unlock()
		out := seen
		seen = nil
		return out
	}
}

func versions(hellos []*daemonv1.HelloRequest) (out []string) {
	for _, r := range hellos {
		out = append(out, r.GetContractVersion())
	}
	return out
}

// A daemon of today with the panel of 1.0.0-beta.1, as after a rollback of the
// panel: the link stands, nothing unknown is sent, and the events keep their
// order. As soon as the panel is updated again, the link speaks v1.13.
//
// The harness accepts each assertion once, like a panel: the second Hello needs
// one of its own.
//
// Task: TASK-0674 AC-02
func TestLinkWithThePanelOfBeta1(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		known := beta1(t)
		h := newLinkHarness(t)
		defer h.close()
		var logs bytes.Buffer
		h.client.Logger = slog.New(slog.NewTextHandler(&logs, nil))
		h.client.System = func() *daemonv1.SystemInfo {
			s := &daemonv1.SystemInfo{}
			filled(s.ProtoReflect(), 0, 3)
			s.ApiPort = 8443
			return s
		}
		server := ids.New(ids.Server)
		for _, reason := range []daemonv1.ExitReason{daemonv1.ExitReason_EXIT_REASON_PORT_CONFLICT, daemonv1.ExitReason_EXIT_REASON_OOM_KILLED} {
			if err := h.store.Commit(t.Context(), nil, nil, &daemonv1.ServerStateChanged{ServerId: server, State: daemonv1.ServerState_SERVER_STATE_OFFLINE, ExitReason: &reason}); err != nil {
				t.Fatal(err)
			}
		}
		outdated := true
		hellos := oldPanel(h, func() bool { return outdated })
		if got := h.client.Contract(); got != "" {
			t.Fatalf("before the first Hello: %s", got)
		}

		session := func() (*peer, func() error) {
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- h.client.session(ctx) }()
			return <-h.peers, func() error { cancel(); return <-done }
		}
		p, end := session()
		said := hellos()
		if got := versions(said); !slices.Equal(got, []string{"v1.13", "v1.12"}) {
			t.Fatalf("Hellos %v", got)
		}
		if unknown := unknownToBeta1(known, said[1].ProtoReflect()); len(unknown) > 0 || len(unknownToBeta1(known, said[0].ProtoReflect())) == 0 {
			t.Errorf("the second Hello has %v", unknown)
		}
		if said[1].GetSystem().GetApiPort() != 8443 || said[1].GetEnrollmentEpoch() != 1 {
			t.Errorf("Hello %v", said[1])
		}
		for seq, want := range []daemonv1.ExitReason{daemonv1.ExitReason_EXIT_REASON_UNSPECIFIED, daemonv1.ExitReason_EXIT_REASON_OOM_KILLED} {
			m := <-p.outgoing
			if e := m.GetStateChanged(); e.GetSeq() != uint64(seq)+1 || e.GetExitReason() != want || e.GetServerId() != server {
				t.Errorf("event %v, want %v", m, want)
			}
			if unknown := unknownToBeta1(known, m.ProtoReflect()); len(unknown) > 0 {
				t.Errorf("sent %v", unknown)
			}
		}
		if got := h.client.Contract(); got != "v1.12" {
			t.Errorf("the session speaks %s", got)
		}
		if err := end(); err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if got := strings.Count(logs.String(), "level=WARN msg=\"the panel speaks an older NodeLink version than this daemon; update the panel\" contract_version=v1.12"); got != 1 {
			t.Errorf("%d warnings:\n%s", got, &logs)
		}

		if got := h.client.Contract(); got != "" {
			t.Errorf("without a session: %s", got)
		}

		// The next session asks again, and does not warn again.
		logs.Reset()
		_, end = session()
		if got := versions(hellos()); !slices.Equal(got, []string{"v1.13", "v1.12"}) || strings.Contains(logs.String(), "NodeLink version") {
			t.Errorf("Hellos %v, log %s", got, &logs)
		}
		_ = end()
		outdated = false
		p, end = session()
		if got := versions(hellos()); !slices.Equal(got, []string{"v1.13"}) || h.client.Contract() != "v1.13" {
			t.Errorf("Hellos %v, then %s", got, h.client.Contract())
		}
		if m := <-p.outgoing; m.GetStateChanged().GetExitReason() != daemonv1.ExitReason_EXIT_REASON_PORT_CONFLICT {
			t.Errorf("event %v", m)
		}
		if !strings.Contains(logs.String(), "the panel speaks the daemon's NodeLink version again") {
			t.Errorf("log %s", &logs)
		}
		_ = end()
	})
}

// Only the version makes the daemon try again; any other refusal stays what it
// is. When the panel knows neither version, its own text tells what to do.
//
// Task: TASK-0674 AC-02
func TestOnlyAnUnknownVersionIsSaidAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		answer error
		hellos []string
	}{
		"both versions refused": {remoteError(connect.CodeFailedPrecondition, "contract_version v2.1 or v2.0 required; update the daemon"), []string{"v1.13", "v1.12"}},
		"another condition":     {remoteError(connect.CodeFailedPrecondition, "event sequence gap"), []string{"v1.13"}},
		"another code":          {remoteError(connect.CodeInvalidArgument, "contract_version v1.11 or v1.10 required"), []string{"v1.13"}},
		"not from the panel":    {connect.NewError(connect.CodeFailedPrecondition, refusedByBeta1), []string{"v1.13"}},
		"no answer":             {connect.NewError(connect.CodeUnavailable, "connection refused"), []string{"v1.13"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				h := newLinkHarness(t)
				defer h.close()
				var said []*daemonv1.HelloRequest
				h.hello = func(r *daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
					said = append(said, r)
					return nil, tc.answer
				}
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				err := h.client.session(ctx)
				if connect.CodeOf(err) != connect.CodeOf(tc.answer) || !strings.Contains(err.Error(), tc.answer.Error()) {
					t.Errorf("session: %v", err)
				}
				if got := versions(said); !slices.Equal(got, tc.hellos) {
					t.Errorf("Hellos %v, want %v", got, tc.hellos)
				}
				if got := h.client.Contract(); got != "" {
					t.Errorf("without a session: %s", got)
				}
			})
		})
	}
}

// keepingBackend keeps the commands as the server manager gets them.
type keepingBackend struct {
	testBackend
	commands chan *daemonv1.Command
}

func (b keepingBackend) Submit(ctx context.Context, c *daemonv1.Command) (*daemonv1.ConnectRequest, error) {
	b.commands <- c
	return b.testBackend.Submit(ctx, c)
}

// Node settings without a daemon block are an order to go back to the defaults
// only from a panel that knows the block. Until a Hello was accepted, and between
// two sessions, nobody knows which panel answers a GetServer; nor when the answer
// was made before a Hello and arrives after it.
//
// Task: TASK-0674 AC-02, AC-04
func TestSettingsWithoutADaemonBlock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newLinkHarness(t)
		defer h.close()
		outdated := false
		oldPanel(h, func() bool { return outdated })
		inner := h.hello
		h.hello = func(r *daemonv1.HelloRequest) (*daemonv1.HelloResponse, error) {
			res, err := inner(r)
			if err == nil {
				res.NodeSettings = &daemonv1.NodeSettings{SettingsRevision: 3}
			}
			return res, err
		}
		h.settings = &daemonv1.NodeSettings{SettingsRevision: 3}
		journal := keepingBackend{commands: make(chan *daemonv1.Command, 1)}
		h.client.Backend = journal

		var got, atHello *daemonv1.NodeSettings
		h.client.Settings = func(_ context.Context, s *daemonv1.NodeSettings) { got = s }
		h.client.HelloSettings = func(_ context.Context, s *daemonv1.NodeSettings) error { atHello = s; return nil }
		check := func(what string, s *daemonv1.NodeSettings, want bool) {
			t.Helper()
			if s.GetSettingsRevision() != 3 || (s.Daemon != nil) != want || s.GetDaemon() != nil && proto.Size(s.GetDaemon()) > 0 {
				t.Errorf("%s: settings %v, want an empty block: %t", what, s, want)
			}
		}
		getServer := func(what string, want bool) {
			t.Helper()
			got = nil
			if _, err := h.client.GetSpec(t.Context(), ids.New(ids.Server)); err != nil {
				t.Fatal(err)
			}
			check(what+", GetServer", got, want)
		}
		session := func() (p *peer, end func()) {
			ctx, cancel := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- h.client.session(ctx) }()
			return <-h.peers, func() {
				t.Helper()
				cancel()
				if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
					t.Error(err)
				}
			}
		}

		getServer("before the first Hello", false)
		for _, old := range []bool{false, true} {
			outdated = old
			what := map[bool]string{false: "v1.13", true: "v1.12"}[old]
			p, end := session()
			if h.client.Contract() != what {
				t.Fatalf("the session speaks %s", h.client.Contract())
			}
			check(what+", Hello", atHello, !old)
			getServer(what, !old)
			settings := func() *daemonv1.NodeSettings { return &daemonv1.NodeSettings{SettingsRevision: 3} }
			for _, c := range []*daemonv1.Command{
				{Action: &daemonv1.Command_ApplyNodeSettings{ApplyNodeSettings: &daemonv1.ApplyNodeSettings{NodeSettings: settings()}}},
				{Action: &daemonv1.Command_UpdateResources{UpdateResources: &daemonv1.UpdateResources{ServerId: ids.New(ids.Server), BaseGeneration: 1, NewGeneration: 2, NodeSettings: settings()}}},
			} {
				c.CommandId, c.ExpiresAt = ids.New(ids.Command), timestamppb.New(time.Now().Add(time.Minute))
				p.incoming <- &daemonv1.ConnectResponse{Msg: &daemonv1.ConnectResponse_Command{Command: c}}
				c = <-journal.commands
				check(fmt.Sprintf("%s, %T", what, c.GetAction()), cmp.Or(c.GetApplyNodeSettings().GetNodeSettings(), c.GetUpdateResources().GetNodeSettings()), !old)
			}
			end()
			getServer("after a session of "+what, false)
		}

		// The panel answers a GetServer by the version it has for the node, and
		// accepts a Hello before the answer arrives.
		outdated = false
		var end func()
		h.beforeSpec = func() { _, end = session() }
		getServer("a Hello in between", false)
		h.beforeSpec = nil
		getServer("the next one", true)

		// The session ends, and the next one begins, during a GetServer.
		h.beforeSpec = func() { end(); _, end = session() }
		getServer("another session", false)
		end()

		// A block that is there arrives as it is, from any panel.
		h.settings.Daemon = &daemonv1.DaemonSettings{Listen: new(":9443")}
		h.beforeSpec = nil
		if _, err := h.client.GetSpec(t.Context(), ids.New(ids.Server)); err != nil || got.GetDaemon().GetListen() != ":9443" {
			t.Errorf("a block without a session: %v, %v", got, err)
		}
	})
}
