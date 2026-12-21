package schedules

import (
	"context"
	"errors"
	"slices"

	apierrors "github.com/halvo/halvo/gen/errors"
	openapi "github.com/halvo/halvo/gen/openapi"
	"github.com/halvo/halvo/internal/panel/authz"
	"github.com/halvo/halvo/internal/panel/platform/jsonbody"
	"github.com/halvo/halvo/internal/panel/platform/problem"
)

// Export returns the portable configuration of a schedule.
func (s *Service) Export(ctx context.Context, sub authz.Subject, server, id string) (openapi.ScheduleDocument, error) {
	v, err := s.Get(ctx, sub, server, id)
	if err != nil {
		return openapi.ScheduleDocument{}, err
	}
	tasks := make([]openapi.TaskCreate, 0, len(v.Tasks))
	for _, task := range v.Tasks {
		var payload openapi.TaskPayload
		if err := payload.UnmarshalJSON(task.Payload); err != nil {
			return openapi.ScheduleDocument{}, err
		}
		offset := int64(task.Offset)
		tasks = append(tasks, openapi.TaskCreate{
			Sequence: int64(task.Sequence), Action: openapi.TaskCreateAction(task.Action),
			Payload: payload, OffsetSeconds: &offset, ContinueOnFailure: &task.Continue,
		})
	}
	return openapi.ScheduleDocument{
		Format: openapi.ScheduleDocumentFormatV1,
		Schedule: openapi.ScheduleCreate{
			Name: v.Name, Cron: v.Cron, Timezone: &v.Timezone,
			Active: &v.Active, OnlyWhenOnline: &v.OnlyOnline, Tasks: &tasks,
		},
	}, nil
}

// Import validates the document envelope and saves it with the caller's authority.
func (s *Service) Import(ctx context.Context, sub authz.Subject, server string, document jsonbody.Object) (Schedule, error) {
	var f jsonbody.Fields
	f.Only("", document, "format", "schedule")
	if format, ok := f.String("", document, "format", true); ok && format != string(openapi.ScheduleDocumentFormatV1) {
		f.Add("/format", apierrors.ValidationFailed)
	}
	obj, _ := f.Object("", document, "schedule")
	if err := f.Err(); err != nil {
		return Schedule{}, err
	}
	v, err := s.save(ctx, sub, server, "", obj, true)
	if p, ok := errors.AsType[*problem.Error](err); ok && len(p.Fields) > 0 {
		result := *p
		result.Fields = slices.Clone(p.Fields)
		for i := range result.Fields {
			result.Fields[i].Pointer = "/schedule" + result.Fields[i].Pointer
		}
		return v, &result
	}
	return v, err
}
