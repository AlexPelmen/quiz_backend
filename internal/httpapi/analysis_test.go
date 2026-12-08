package httpapi_test

import (
	"io"
	"log/slog"
	"testing"

	"devkeeper.com/quiz/internal/domain"
	"devkeeper.com/quiz/internal/httpapi"
	"devkeeper.com/quiz/internal/service"
	"devkeeper.com/quiz/internal/testutil"
)

func TestAnalysisSettingsAndRunAPI(t *testing.T) {
	_, uow := testutil.Database(t)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	call := client(t, httpapi.Router(service.New(uow, logger, ""), logger))

	call("PUT", "/api/v1/analysis/settings", `{"default":[{"subscribers":1,"tracks":2,"albums":1}]}`, 400)
	call("PUT", "/api/v1/analysis/settings", `{"default":[{"subscribers":0,"tracks":0,"albums":1}]}`, 400)
	call("PUT", "/api/v1/analysis/settings",
		`{"default":[{"subscribers":100000,"tracks":10,"albums":6},{"subscribers":0,"tracks":1,"albums":1}],"tags":[]}`, 200)

	var settings domain.AnalysisSettings
	decodeResult(t, call("GET", "/api/v1/analysis/settings", "", 200), &settings)
	if len(settings.Default) != 2 || settings.Default[0].Subscribers != 0 || settings.Default[1].Tracks != 10 ||
		settings.Default[1].Albums != 6 {
		t.Fatalf("таблица целей: %+v", settings)
	}
	var run domain.ParseRun
	decodeResult(t, call("POST", "/api/v1/analysis/runs", "", 201), &run)
	call("POST", "/api/v1/analysis/runs", "", 409)
	call("GET", "/api/v1/parsing-runs/"+run.ID.String(), "", 404)
	call("POST", "/api/v1/parsing-runs/"+run.ID.String()+"/stop", "", 404)

	var runs []domain.ParseRun
	decodeResult(t, call("GET", "/api/v1/analysis/runs?limit=1", "", 200), &runs)
	if len(runs) != 1 || runs[0].ID != run.ID || runs[0].Status != "pending" {
		t.Fatalf("очередь анализа: %+v", runs)
	}
}
