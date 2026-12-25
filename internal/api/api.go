// Package api serves mangest's JSON API. docs/api.md is its contract.
package api

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"path"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"mangest/internal/access"
	"mangest/internal/approvals"
	"mangest/internal/audit"
	"mangest/internal/auth"
	"mangest/internal/credentials"
	"mangest/internal/inventory"
	"mangest/internal/people"
	"mangest/internal/projects"
	"mangest/internal/repos"
	"mangest/internal/revisions"
	"mangest/internal/runs"
	"mangest/internal/schedules"
	"mangest/internal/servers"
	"mangest/internal/standards"
	"mangest/internal/tags"
	"mangest/internal/targets"
	"mangest/internal/tasks"
	"mangest/internal/webhooks"
)

// Config holds what the API needs from the program.
type Config struct {
	// Version is reported by GET /api/health.
	Version string
	// RunnerIsolation is reported by GET /api/health, worked out once at
	// startup (docs/api-isolation.md).
	RunnerIsolation RunnerIsolation
	// Logger records failures. Request bodies are never logged.
	Logger *slog.Logger
	// Access finds the acting person and their roles. Without it every
	// call under a project, and GET /api/me, answers internal_error; only
	// tests of other calls leave it out.
	Access *access.Service
	// Projects keeps projects and environments. Without it their calls
	// answer internal_error; only tests of other calls leave it out.
	Projects *projects.Service
	// People keeps users, groups and who has which role in a project.
	// Without it their calls answer internal_error; only tests of other
	// calls leave it out.
	People *people.Service
	// Audit reads the trail of changes. Without it GET …/events answers
	// internal_error; only tests of other calls leave it out.
	Audit *audit.Service
	// Servers keeps server records. Without it the server calls answer
	// internal_error; only tests of other calls leave it out.
	Servers *servers.Service
	// Repos keeps repository records and checkouts. Without it the
	// repository calls answer internal_error; only tests of other calls
	// leave it out.
	Repos *repos.Service
	// Inventory reads a repository's inventory files. Without it the
	// inventory calls answer internal_error; only tests of other calls
	// leave it out.
	Inventory *inventory.Service
	// Runs starts runs and keeps their records. Without it, or without
	// Servers and Repos, the run calls answer internal_error; only tests
	// of other calls leave it out.
	Runs *runs.Service
	// Tasks keeps tasks. Without it the task calls answer internal_error;
	// only tests of other calls leave it out.
	Tasks *tasks.Service
	// Targets answers which servers a playbook targets. Without it that
	// call answers internal_error; only tests of other calls leave it out.
	Targets *targets.Service
	// Tags keeps tags and playbook notes. Without it their calls, and a
	// list asked for with ?tag=, answer internal_error; only tests of other
	// calls leave it out.
	Tags *tags.Service
	// Credentials stores encrypted project credentials. Without it their
	// calls answer internal_error; only tests of other calls leave it out.
	Credentials *credentials.Service
	// Schedules manages recurring cron task schedules.
	Schedules *schedules.Service
	// Webhooks manages outbound run completion notifications.
	Webhooks *webhooks.Service
	// Approvals manages two-person run approvals for protected environments.
	Approvals *approvals.Service
	// Revisions keeps the snapshots approvals are bound to
	// (docs/api-execution.md). Without it no request into a
	// require_approval environment can be made: it answers
	// revision_unavailable, fail closed.
	Revisions *revisions.Store
	// Standards reads which servers meet which standard. Without it GET
	// …/standards answers internal_error; only tests of other calls leave
	// it out.
	Standards *standards.Service
	// Auth handles password verification and session cookies. Nil means
	// auth is not configured (status answers auth_enabled=false).
	Auth *auth.Service
	// AllowRemote enables non-loopback Host/Origin requests when serving
	// beyond loopback.
	AllowRemote bool
	// PublicURL is the external origin (http://... or https://...) used
	// behind a reverse proxy.
	PublicURL string
	// SecureCookies forces the Secure attribute on session cookies.
	SecureCookies bool
}

// Server routes API calls. It is an http.Handler.
type Server struct {
	mux         *http.ServeMux
	version     string
	isolation   RunnerIsolation
	log         *slog.Logger
	access      *access.Service
	projects    *projects.Service
	people      *people.Service
	audit       *audit.Service
	servers     *servers.Service
	repos       *repos.Service
	inventory   *inventory.Service
	runs        *runs.Service
	tasks       *tasks.Service
	targets     *targets.Service
	tags        *tags.Service
	credentials *credentials.Service
	schedules   *schedules.Service
	webhooks    *webhooks.Service
	approvals   *approvals.Service
	standards   *standards.Service
	auth        *auth.Service

	allowRemote   bool
	publicHost    string
	publicOrigin  string
	publicHTTPS   bool
	secureCookies bool
	csrf          *http.CrossOriginProtection

	// afterSync, when set, is called by a run's start between its sync and
	// its scan. Tests use it to sync the same repository meanwhile.
	afterSync func()
	// afterRepoSync, when set, is called by a person's sync between the
	// sync and its follow-up reads. Tests only.
	afterRepoSync func()
	// beforeHandoff, when set, is called by a bound run's last guard
	// before it checks anything. Tests only.
	beforeHandoff func()
	// revisions keeps the approved snapshots (docs/api-execution.md).
	revisions *revisions.Store
	// beforeApprovedLaunch, when set, is called by approve between claiming
	// the request and starting its run. Tests only.
	beforeApprovedLaunch func()
	// liveWriteTimeout is how long a watcher of a run's live output may
	// take to accept what is sent before it is dropped.
	liveWriteTimeout time.Duration
	// routes lists every pattern registered, so a test can check that it
	// knows the role each one needs.
	routes []string

	// repoTaskMu serializes task reconciliation (syncRepo, changeRepo,
	// connectRepo) per repository so concurrent calls never read stale flags
	// or interleave on different commits.
	repoTaskMu    sync.Mutex
	repoTaskLocks map[int64]*sync.Mutex
}

// New builds the API with every route registered.
func New(cfg Config) *Server {
	log := cfg.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	s := &Server{mux: http.NewServeMux(), version: cfg.Version, isolation: cfg.RunnerIsolation, log: log,
		access: cfg.Access, projects: cfg.Projects, people: cfg.People, audit: cfg.Audit,
		servers: cfg.Servers, repos: cfg.Repos, inventory: cfg.Inventory, runs: cfg.Runs, tasks: cfg.Tasks, targets: cfg.Targets, tags: cfg.Tags,
		credentials: cfg.Credentials, schedules: cfg.Schedules, webhooks: cfg.Webhooks, approvals: cfg.Approvals, standards: cfg.Standards, auth: cfg.Auth, allowRemote: cfg.AllowRemote, secureCookies: cfg.SecureCookies,
		csrf:             http.NewCrossOriginProtection(),
		liveWriteTimeout: defaultLiveWriteTimeout,
		repoTaskLocks:    map[int64]*sync.Mutex{}}
	if cfg.PublicURL != "" {
		if u, err := url.Parse(cfg.PublicURL); err == nil && u.Hostname() != "" {
			s.publicHost = strings.ToLower(u.Hostname())
			s.publicOrigin = strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
			s.publicHTTPS = strings.EqualFold(u.Scheme, "https")
			_ = s.csrf.AddTrustedOrigin(s.publicOrigin)
		}
	}
	s.handle("GET /api/health", s.health)
	s.routeAuth()
	s.routeProjects()
	s.routePeople()
	s.routeServers()
	s.routeRepos()
	s.routeInventory()
	s.routeRuns()
	s.routeTasks()
	s.routeTaskRuns()
	s.routeTargets()
	s.routeTags()
	s.routeCredentials()
	s.routeSchedules()
	s.routeWebhooks()
	s.routeApprovals()
	s.routeStandards()
	s.routeFavorites()
	s.routePresets()
	s.routeFacts()
	s.revisions = cfg.Revisions
	if s.approvals != nil {
		if s.revisions == nil {
			s.revisions = s.approvals.Revisions()
		} else {
			s.approvals.SetRevisions(s.revisions)
		}
	}
	if s.schedules != nil {
		s.schedules.SetRunner(s.ExecuteScheduledRun)
		if s.approvals != nil {
			s.schedules.SetApprovals(s.approvals)
			s.schedules.SetCapture(s.captureForSchedule)
		}
	}
	if s.runs != nil && (s.webhooks != nil || (s.schedules != nil && s.approvals != nil)) {
		whs, sched, apps, log := s.webhooks, s.schedules, s.approvals, s.log
		s.runs.SetOnFinished(func(id int64) {
			// docs/api-execution.md, 13: the end of a schedule's bound start
			// decides what its next start runs, before that start is due.
			if sched != nil && apps != nil {
				if err := sched.ApplyRunOutcome(context.Background(), id); err != nil {
					log.Warn("could not take a scheduled run's end into account; the schedule's next start does", "run", id, "error", err)
				}
			}
			if whs != nil {
				whs.NotifyRunAsync(id)
			}
		})
		if whs != nil {
			s.runs.SetOnStandardChanged(func(project, task int64, notMet, checkFailed, unknown, servers int) {
				whs.NotifyStandardChangedAsync(project, task, webhooks.StandardCounts{NotMet: notMet, CheckFailed: checkFailed, Unknown: unknown}, servers)
			})
		}
	}
	return s
}

// handlerFunc is a route. A returned *apiError is sent as it is; any other
// error is logged and answered with internal_error.
type handlerFunc func(w http.ResponseWriter, r *http.Request) error

func (s *Server) handle(pattern string, h handlerFunc) {
	s.routes = append(s.routes, pattern)
	s.mux.Handle(pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := h(w, r); err != nil {
			s.writeError(w, r, err)
		}
	}))
}

// ServeHTTP answers one request.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	tw := &trackingWriter{ResponseWriter: w}
	defer func() {
		v := recover()
		if v == nil {
			return
		}
		if v == http.ErrAbortHandler {
			panic(v)
		}
		s.log.Error("request failed", "method", r.Method, "path", r.URL.Path, "panic", v, "stack", string(debug.Stack()))
		if !tw.wroteHeader {
			writeError(tw, errInternal)
		}
	}()

	if err := s.checkHostAndOrigin(r); err != nil {
		writeError(tw, err)
		return
	}
	if err := s.checkCSRF(r); err != nil {
		writeError(tw, err)
		return
	}

	if a, ok := artifactRequest(r); ok {
		// Not clean is not found, as for every other call below. A whole
		// body is read before the download, as before every call.
		if !cleanArtifactRequest(a) {
			writeError(tw, errNotFound)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			tw.Header().Set("Allow", "GET, HEAD")
			writeError(tw, errMethodNotAllowed)
			return
		}
		if err := takeBody(tw, r); err != nil {
			s.writeError(tw, r, err)
			return
		}
		at := slice1Path
		if !a.slice1 {
			var err error
			if at, err = parseProjectPath(a.project); err != nil {
				s.writeError(tw, r, err)
				return
			}
		}
		err := s.inProject(tw, r, at, access.Viewer, func(w http.ResponseWriter, r *http.Request, sc scope) error {
			return s.downloadArtifact(w, r, sc, a.id, a.rel)
		})
		if err != nil {
			s.writeError(tw, r, err)
		}
		return
	}

	// ServeMux would redirect a path that is not clean, such as /api//health,
	// to its clean form. No API path has an empty or dot segment, so it is
	// not found (docs/api-slice-2.md, "Small corrections to slice 1").
	if !cleanPath(r.URL.Path) {
		writeError(tw, errNotFound)
		return
	}

	// ServeMux answers unknown routes and wrong methods in plain text. Ask it
	// which of the two applies, then answer with the error body instead.
	h, pattern := s.mux.Handler(r)
	if pattern == "" {
		probe := &statusProbe{header: http.Header{}}
		h.ServeHTTP(probe, r)
		if probe.status == http.StatusMethodNotAllowed {
			tw.Header().Set("Allow", probe.header.Get("Allow"))
			writeError(tw, errMethodNotAllowed)
			return
		}
		writeError(tw, errNotFound)
		return
	}
	// docs/api-slice-2.md makes a body over 1 MiB body_too_large on every
	// call. Read before the handler, so one that ignores its body, such as
	// a delete, refuses it too, and changes nothing.
	if err := takeBody(tw, r); err != nil {
		s.writeError(tw, r, err)
		return
	}
	s.mux.ServeHTTP(tw, r)
}

// errStopping is the cause of every request context once the server begins
// to stop.
var errStopping = errors.New("mangest is stopping")

// cleanPath reports whether p has no empty, "." or ".." segment, as
// ServeMux judges it: a trailing slash is allowed.
func cleanPath(p string) bool {
	if p == "" || p[0] != '/' {
		return false
	}
	c := path.Clean(p)
	if strings.HasSuffix(p, "/") && c != "/" {
		c += "/"
	}
	return c == p
}

// cleanArtifactRequest reports whether a download's path has no empty,
// "." or ".." part, as cleanPath judges other paths, in the project's id,
// the run's id or in rel, the artifact path. An artifact path that leaves
// the artifacts folder by its text is left to the download, which refuses
// it with invalid_path as in slice 1; so are the empty path and one with a
// trailing slash, which name no file.
func cleanArtifactRequest(a artifactPath) bool {
	parts := []string{a.id}
	if !a.slice1 {
		parts = append(parts, a.project)
	}
	for _, part := range parts {
		switch part {
		case "", ".", "..":
			return false
		}
	}
	rel := a.rel
	if rel == "" || runs.LeavesArtifacts(rel) {
		return true
	}
	for _, part := range strings.Split(strings.TrimSuffix(rel, "/"), "/") {
		if part == "" || part == "." {
			return false
		}
	}
	return true
}

// Serve answers requests on ln until ctx ends. It then ends every request's
// context, so work a request started stops, and gives open requests up to
// 10 seconds to answer.
func Serve(ctx context.Context, ln net.Listener, h http.Handler, log *slog.Logger) error {
	base, stopRequests := context.WithCancelCause(context.WithoutCancel(ctx))
	defer stopRequests(nil)
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
		BaseContext:       func(net.Listener) context.Context { return base },
	}
	served := make(chan error, 1)
	go func() { served <- srv.Serve(ln) }()

	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}

	// Ending the request contexts stops what open requests started, such as
	// a version probe, so they answer now instead of using up the grace
	// period, and nothing new starts.
	stopRequests(errStopping)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Warn("open requests did not finish in time and were closed", "error", err)
		if err := srv.Close(); err != nil {
			log.Warn("close HTTP server", "error", err)
		}
	}
	if err := <-served; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// trackingWriter notes whether the response has started, so a panic after
// that point does not write a second header.
type trackingWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (w *trackingWriter) WriteHeader(status int) {
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *trackingWriter) Write(b []byte) (int, error) {
	w.wroteHeader = true
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach Flush on the real writer.
func (w *trackingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// statusProbe records the status and headers ServeMux would have sent.
type statusProbe struct {
	header http.Header
	status int
}

func (p *statusProbe) Header() http.Header { return p.header }
func (p *statusProbe) WriteHeader(status int) {
	if p.status == 0 {
		p.status = status
	}
}
func (p *statusProbe) Write(b []byte) (int, error) {
	p.WriteHeader(http.StatusOK)
	return len(b), nil
}
