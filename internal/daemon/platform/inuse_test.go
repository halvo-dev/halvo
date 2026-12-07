package platform

import (
	"context"
	"testing"

	"github.com/halvo/halvo/internal/daemon/runtime"
	"github.com/halvo/halvo/internal/shared/ids"
)

type tasksRuntime struct {
	server *runtime.Container
	tasks  []runtime.TaskState
}

func (r tasksRuntime) Find(context.Context, string) (*runtime.Container, error) { return r.server, nil }
func (r tasksRuntime) ListTasks(context.Context) ([]runtime.TaskState, error)   { return r.tasks, nil }

// Review S2: a server is in use for the D50 migration while any container
// of it exists: the server container (also stopped), an installer or a
// fixup task; tasks of other servers do not count.
func TestContainersOfCountsEveryRole(t *testing.T) {
	id, other := ids.New(ids.Server), ids.New(ids.Server)
	for name, tc := range map[string]struct {
		rt   tasksRuntime
		want bool
	}{
		"none":            {tasksRuntime{}, false},
		"stopped server":  {tasksRuntime{server: &runtime.Container{ServerID: id}}, true},
		"installer":       {tasksRuntime{tasks: []runtime.TaskState{{Labels: map[string]string{"halvo.server_id": id, "halvo.role": "installer"}}}}, true},
		"fixup":           {tasksRuntime{tasks: []runtime.TaskState{{Labels: map[string]string{"halvo.server_id": id, "halvo.role": "fixup"}}}}, true},
		"other's install": {tasksRuntime{tasks: []runtime.TaskState{{Labels: map[string]string{"halvo.server_id": other, "halvo.role": "installer"}}}}, false},
	} {
		got, err := containersOf(tc.rt)(context.Background(), id)
		if err != nil || got != tc.want {
			t.Fatal(name, got, err)
		}
	}
}
