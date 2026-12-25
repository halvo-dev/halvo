package httpapi_test

import (
	"net/http"

	"github.com/halvo/halvo/internal/panel/paneltest"
)

// eggExportRequests are the matrix rows of TASK-0569: the egg export, its
// report and the duplicate, with requests that succeed for a permitted
// caller.
func (w *world) eggExportRequests() map[string]func(string, paneltest.User) paneltest.Request {
	path := "/api/application/eggs/" + w.eggID
	return map[string]func(string, paneltest.User) paneltest.Request{
		"exportEgg": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: path + "/export?format=plcn_v3&encoding=yaml", Cookie: c}
		},
		"getEggExportReport": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodGet, Path: path + "/export/report?format=ptdl_v2", Cookie: c}
		},
		"duplicateEgg": func(c string, _ paneltest.User) paneltest.Request {
			return paneltest.Request{Method: http.MethodPost, Path: path + "/duplicate", Cookie: c, Body: map[string]any{"name": "Copy"}}
		},
	}
}
