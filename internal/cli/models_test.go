package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Autarquico/codeflock/internal/providers/status"
)

func runModels(t *testing.T, rep status.Report, args ...string) (int, string, string) {
	t.Helper()
	opts := Options{ModelsStatus: func(context.Context) status.Report { return rep }}
	var stdout, stderr bytes.Buffer
	code := RunContextWith(context.Background(), opts, append([]string{"models", "status"}, args...), strings.NewReader(""), &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

var (
	operational = status.Provider{Name: "anthropic", Status: status.Operational}
	hung        = status.Provider{Name: "openai", Status: status.Unknown, Reason: "no answer in time"}
)

// Scenario: Incidencia.
func TestModelsStatusShowsTheIncidentWithItsLink(t *testing.T) {
	degraded := status.Provider{
		Name:       "openai",
		Status:     status.Degraded,
		Incidents:  []status.Incident{{Title: "Elevated errors", Status: "monitoring", Link: "https://status.openai.com/"}},
		Components: []status.Component{{Name: "Responses", Status: "degraded_performance"}},
	}
	code, stdout, stderr := runModels(t, status.Report{Providers: []status.Provider{operational, degraded}})
	if code != 0 || stderr != "" {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	for _, want := range []string{"anthropic: operational", "openai: degraded", "Elevated errors", "https://status.openai.com/", "Responses"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("%q is not in %q", want, stdout)
		}
	}
}

// Scenario: Un provider caído.
func TestModelsStatusWithOneProviderUnknownStillSucceeds(t *testing.T) {
	code, stdout, _ := runModels(t, status.Report{Providers: []status.Provider{operational, hung}})
	if code != 0 || !strings.Contains(stdout, "openai: unknown (no answer in time)") {
		t.Errorf("exit %d, %q", code, stdout)
	}
}

func TestModelsStatusFailsOnlyWhenNothingWasRead(t *testing.T) {
	rep := status.Report{Providers: []status.Provider{{Name: "anthropic", Status: status.Unknown, Reason: "not reachable"}, hung}}
	code, stdout, _ := runModels(t, rep)
	if code != 8 || !strings.Contains(stdout, "anthropic: unknown (not reachable)") {
		t.Errorf("exit %d, %q", code, stdout)
	}
	code, stdout, _ = runModels(t, rep, "--json")
	if code != 8 || !strings.Contains(stdout, `"CF_PROVIDER_USAGE_UNAVAILABLE"`) || !strings.Contains(stdout, `"providers"`) {
		t.Errorf("json: exit %d, %q", code, stdout)
	}
	oneJSONValue(t, stdout)
}

func TestModelsStatusJSONIsOneValue(t *testing.T) {
	code, stdout, _ := runModels(t, status.Report{Providers: []status.Provider{operational, hung}}, "--json")
	var rep status.Report
	if err := json.Unmarshal([]byte(stdout), &rep); code != 0 || err != nil || len(rep.Providers) != 2 {
		t.Errorf("exit %d, %q: %v", code, stdout, err)
	}
	oneJSONValue(t, stdout)
}

// Scenario: Respuesta hostil.
func TestModelsStatusTextHasNoControlCharacters(t *testing.T) {
	hostile := status.Provider{
		Name:       "openai",
		Status:     status.Degraded,
		Incidents:  []status.Incident{{Title: "x\x1b[31m\nfake: operational", Status: "a\x07", Link: "https://a.b/\x1b"}},
		Components: []status.Component{{Name: "c\x1b]0;t\x07", Status: "s"}},
	}
	_, stdout, _ := runModels(t, status.Report{Providers: []status.Provider{operational, hostile}})
	if strings.ContainsAny(stdout, "\x1b\x07") || strings.Count(stdout, "\n") != 4 {
		t.Errorf("%q", stdout)
	}
}
