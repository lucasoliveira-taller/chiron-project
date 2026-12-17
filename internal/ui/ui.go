// Package ui serves the server-rendered web UI of the Copilot. Templates are
// embedded in the binary; html/template escapes every value, and Markdown is
// rendered by a small escaping renderer, because alert, log and LLM content
// is untrusted.
package ui

import (
	"embed"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"incidentcopilot/internal/core"
)

//go:embed templates/*.html
var templateFS embed.FS

// pageSize is the number of incidents per page of the index; older ones are
// on the next pages (?page=2...), so none is hidden.
const pageSize = 50

// maxPage keeps page*pageSize far from overflowing.
const maxPage = 1_000_000

var tmpl = template.Must(template.New("").Funcs(template.FuncMap{
	"label":    label,
	"duration": duration,
	"time":     func(t time.Time) string { return t.UTC().Format("2006-01-02 15:04:05 UTC") },
	"markdown": renderMarkdown,
	"provider": provider,
	"page": func(title string, refresh bool) map[string]any {
		return map[string]any{"Title": title, "Refresh": refresh}
	},
}).ParseFS(templateFS, "templates/*.html"))

// Register adds the UI routes to mux:
//
//	GET /                              incident list
//	GET /incidents/{id}                incident detail
//	GET /incidents/{id}/postmortem.md  postmortem download
func Register(mux *http.ServeMux, store core.Store, log *slog.Logger) {
	h := handlers{store: store, log: log}
	mux.HandleFunc("GET /{$}", h.list)
	mux.HandleFunc("GET /incidents/{id}", h.detail)
	mux.HandleFunc("GET /incidents/{id}/postmortem.md", h.postmortem)
}

type handlers struct {
	store core.Store
	log   *slog.Logger
}

func (h handlers) list(w http.ResponseWriter, r *http.Request) {
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || page < 1 || page > maxPage {
		page = 1
	}
	// Store.List has no offset: read through this page, plus one to know
	// whether an older page exists.
	incs, err := h.store.List(r.Context(), page*pageSize+1)
	if err != nil {
		h.fail(w, "list incidents", err)
		return
	}
	v := listView{Page: page}
	if len(incs) > page*pageSize {
		v.Next, incs = page+1, incs[:page*pageSize]
	}
	v.Incidents = incs[min((page-1)*pageSize, len(incs)):]
	if page > 1 {
		v.Prev = page - 1
	}
	h.render(w, http.StatusOK, "list.html", v)
}

// listView is what list.html renders. Prev and Next are 0 when there is no such page.
type listView struct {
	Incidents  []core.Incident
	Page       int
	Prev, Next int
}

// detailView is what detail.html renders.
type detailView struct {
	Incident   core.Incident
	Latest     *core.Analysis
	Triage     *core.Analysis
	Postmortem *core.Analysis
	Evidence   []evidenceGroup
}

type evidenceGroup struct {
	Source core.EvidenceSource
	Items  []core.Evidence
}

func (h handlers) detail(w http.ResponseWriter, r *http.Request) {
	inc, ok := h.get(w, r)
	if !ok {
		return
	}
	v := detailView{Incident: inc, Triage: latest(inc, core.ModeTriage), Postmortem: postmortemAnalysis(inc)}
	if a, ok := inc.LatestAnalysis(); ok {
		v.Latest = &a
	}
	for _, e := range inc.Evidence {
		i := slices.IndexFunc(v.Evidence, func(g evidenceGroup) bool { return g.Source == e.Source })
		if i < 0 {
			v.Evidence = append(v.Evidence, evidenceGroup{Source: e.Source})
			i = len(v.Evidence) - 1
		}
		v.Evidence[i].Items = append(v.Evidence[i].Items, e)
	}
	h.render(w, http.StatusOK, "detail.html", v)
}

func (h handlers) postmortem(w http.ResponseWriter, r *http.Request) {
	inc, ok := h.get(w, r)
	if !ok {
		return
	}
	a := postmortemAnalysis(inc)
	if a == nil {
		http.Error(w, "this incident has no postmortem yet: it is written when the incident resolves", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff") // untrusted content: never sniff it as HTML
	w.Header().Set("Content-Disposition", `attachment; filename="postmortem-`+inc.ID+`.md"`)
	_, _ = w.Write([]byte(a.PostmortemMarkdown)) // the client went away; nothing left to do
}

// get loads the incident in the path, writing the 404 or 500 page on failure.
func (h handlers) get(w http.ResponseWriter, r *http.Request) (core.Incident, bool) {
	inc, err := h.store.Get(r.Context(), r.PathValue("id"))
	if errors.Is(err, core.ErrNotFound) {
		h.render(w, http.StatusNotFound, "notfound.html", nil)
		return core.Incident{}, false
	}
	if err != nil {
		h.fail(w, "get incident", err)
		return core.Incident{}, false
	}
	return inc, true
}

func (h handlers) render(w http.ResponseWriter, code int, name string, data any) {
	var b strings.Builder
	if err := tmpl.ExecuteTemplate(&b, name, data); err != nil {
		h.fail(w, "render "+name, err)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_, _ = w.Write([]byte(b.String())) // the client went away; nothing left to do
}

func (h handlers) fail(w http.ResponseWriter, what string, err error) {
	h.log.Error("ui: "+what, "error", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}

// latest returns the most recent analysis of mode, or nil.
func latest(inc core.Incident, mode core.Mode) *core.Analysis {
	for i := len(inc.Analyses) - 1; i >= 0; i-- {
		if inc.Analyses[i].Mode == mode {
			return &inc.Analyses[i]
		}
	}
	return nil
}

// postmortemAnalysis returns the most recent analysis with a postmortem, or nil.
func postmortemAnalysis(inc core.Incident) *core.Analysis {
	for i := len(inc.Analyses) - 1; i >= 0; i-- {
		if inc.Analyses[i].PostmortemMarkdown != "" {
			return &inc.Analyses[i]
		}
	}
	return nil
}

// label returns the incident label key from the common labels, else from its first alert.
func label(inc core.Incident, key string) string {
	if v := inc.CommonLabels[key]; v != "" {
		return v
	}
	if len(inc.Alerts) > 0 {
		return inc.Alerts[0].Labels[key]
	}
	return ""
}

// duration is how long the incident lasted, or has lasted so far.
func duration(inc core.Incident) string {
	end := time.Now()
	if inc.EndedAt != nil {
		end = *inc.EndedAt
	}
	return end.Sub(inc.StartedAt).Round(time.Second).String()
}

// provider names the LLM provider of a model id: the Copilot only has two.
func provider(model string) string {
	if strings.HasPrefix(strings.ToLower(model), "claude") {
		return "Claude"
	}
	return "OpenAI"
}
