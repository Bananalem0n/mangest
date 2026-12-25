// Command mangest serves the mangest API, and its web page, on this machine.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"mangest/internal/access"
	"mangest/internal/api"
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
	"mangest/internal/sandbox"
	"mangest/internal/schedules"
	"mangest/internal/secrets"
	"mangest/internal/servers"
	"mangest/internal/standards"
	"mangest/internal/store"
	"mangest/internal/tags"
	"mangest/internal/targets"
	"mangest/internal/tasks"
	"mangest/internal/web"
	"mangest/internal/webhooks"
)

// version is stamped by scripts/build.sh from the file VERSION, with
// -ldflags "-X main.version=...". A plain go build says dev.
var version = "dev"

// runsShutdownTimeout bounds how long mangest waits, when it stops, for
// running runs to stop and be recorded. Each run's Ansible is killed after
// a few seconds, so this is only reached when the database cannot be
// written.
const runsShutdownTimeout = 30 * time.Second

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	go func() {
		// After the first signal, a second one stops the program at once
		// instead of waiting for open requests.
		<-ctx.Done()
		stop()
	}()
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr, net.Listen)
	stop()
	os.Exit(code)
}

// listenFunc opens the socket. Tests pass one that proves no socket was
// opened.
type listenFunc func(network, address string) (net.Listener, error)

// run is the program. It returns the exit status: 0 after a clean stop when
// ctx ends, 2 for wrong usage, 1 when it cannot start.
func run(ctx context.Context, args []string, stdout, stderr io.Writer, listen listenFunc) int {
	return runWithInput(ctx, args, os.Stdin, stdout, stderr, listen)
}

func runWithInput(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, listen listenFunc) int {
	if len(args) > 0 && args[0] == "set-password" {
		return runSetPassword(ctx, args[1:], stdin, stdout, stderr)
	}
	if len(args) > 0 && args[0] == "rotate-key" {
		return runRotateKey(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "emergency-stop" {
		return runEmergencyStop(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "backup" {
		return runBackup(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "restore" {
		return runRestore(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "upgrade-impact" {
		return runUpgradeImpact(ctx, args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "run-artifacts" {
		if len(args) != 1 || sandbox.RunArtifacts() != nil {
			return 1
		}
		return 0
	}
	if len(args) > 0 && args[0] == "run-exec" {
		if len(args) != 2 || args[1] != "/work/spec.json" {
			fmt.Fprintln(stderr, "Usage: mangest run-exec /work/spec.json")
			return 2
		}
		if err := sandbox.Exec(); err != nil {
			fmt.Fprintln(stderr, "run-exec could not start inside the runner unit.")
			return 1
		}
		return 0
	}
	if len(args) > 0 && args[0] == "runner-unit" {
		return runRunnerUnit(ctx, args[1:], stdout, stderr)
	}
	flags := flag.NewFlagSet("mangest", flag.ContinueOnError)
	flags.SetOutput(stderr)
	listenAddr := flags.String("listen", "127.0.0.1:8080", "`host:port` to serve the API on. The host must be 127.0.0.1, ::1 or localhost unless --allow-remote is set")
	dataDir := flags.String("data", "./data", "`folder` for the database and run files, created if missing")
	keyFile := flags.String("key-file", "", "path to the 32-byte credential master key file (defaults to <data>/master.key)")
	showVersion := flags.Bool("version", false, "print the version and exit")
	allowRemote := flags.Bool("allow-remote", false, "allow non-loopback --listen addresses and require sign-in")
	publicURL := flags.String("public-url", "", "external base `URL` (http:// or https://) when served behind a reverse proxy; requires sign-in, as --allow-remote does")
	secureCookies := flags.Bool("secure-cookies", false, "always set the Secure attribute on session cookies")
	requireAuth := flags.Bool("require-auth", false, "require sign-in on loopback even before a password is set")
	keepLogsDays := flags.Int("keep-logs-days", 0, "delete the output of runs that ended more than this many `days` ago; 0 keeps it for ever")
	allowLoopbackWebhooks := flags.Bool("allow-loopback-webhooks", false, "let webhooks send to loopback addresses on this machine, for tests and demos; refused with --allow-remote")
	keepArtifactsDays := flags.Int("keep-artifacts-days", 0, "delete the artifacts of runs that ended more than this many `days` ago; 0 keeps them for ever")
	evidenceMaxKiBRaw := flags.String("evidence-max-kib", "1024", "largest findings file read after a check run, in `KiB` (64 to 8192)")
	allowSelfReview := flags.Bool("allow-self-review", false, "let an environment that requires approval set review_by to self, so the asker may approve their own run there (recorded as not independent); without it every approval needs a second person and no API call turns self-review on")
	isolationValue := flags.String("runner-isolation", "auto", "run Ansible in an OS sandbox: off, auto or required (env "+runnerIsolationEnv+")")
	flags.Usage = func() {
		fmt.Fprintf(flags.Output(), "Usage:\n  mangest [--listen 127.0.0.1:8080] [--data ./data] [--allow-remote] [--public-url https://...] [--runner-isolation auto]\n  mangest set-password [--data ./data] [--email admin@localhost]\n  mangest rotate-key [--data ./data] [--key-file path] [--new-key-file path]\n  mangest emergency-stop --data DIR --project ID --reason TEXT\n  mangest backup [--data ./data] --out backup.tar\n  mangest restore backup.tar --data ./new-data [--key-file master.key]\n  mangest upgrade-impact [--data ./data]\n  mangest runner-unit --data /var/lib/mangest/data [--bin path] --print unit|polkit\n  mangest --version\n\n")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "mangest: unexpected argument %q. Run mangest --help to see the flags.\n", flags.Arg(0))
		return 2
	}
	if *showVersion {
		fmt.Fprintf(stdout, "mangest %s\n", version)
		return 0
	}
	var (
		addr string
		err  error
	)
	if *allowRemote && *allowLoopbackWebhooks {
		fmt.Fprintln(stderr, "mangest: --allow-loopback-webhooks is for tests and demos on one machine and cannot be used with --allow-remote.")
		return 2
	}
	if *allowRemote {
		addr, err = remoteAddress(*listenAddr)
	} else {
		addr, err = loopbackAddress(*listenAddr)
	}
	if err != nil {
		fmt.Fprintf(stderr, "mangest: %v\n", err)
		return 2
	}
	cleanedPublicURL, err := validatePublicURL(*publicURL)
	if err != nil {
		fmt.Fprintf(stderr, "mangest: %v\n", err)
		return 2
	}
	if *keepLogsDays < 0 || *keepArtifactsDays < 0 {
		fmt.Fprintln(stderr, "mangest: --keep-logs-days and --keep-artifacts-days must be 0 (keep for ever) or a number of days.")
		return 2
	}
	evidenceMaxBytes, err := parseEvidenceMaxBytes(*evidenceMaxKiBRaw)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if *dataDir == "" {
		fmt.Fprintln(stderr, "mangest: --data is empty. Give the folder mangest keeps its data in, for example --data ./data.")
		return 2
	}
	isolationMode, err := runnerIsolation(flags, *isolationValue)
	if err != nil {
		fmt.Fprintf(stderr, "mangest: %v\n", err)
		return 2
	}

	log := slog.New(slog.NewTextHandler(stderr, nil))

	// Taken before anything in the data folder is read or changed, and
	// held until every run has stopped: Recover below ends the runs left
	// running, which is right only if no other mangest runs them.
	unlock, err := lockDataDir(*dataDir)
	if errors.Is(err, errDataInUse) {
		log.Error("another mangest is already using this data folder. Stop it first, or start this one with a different --data folder", "data", *dataDir)
		return 1
	}
	if err != nil {
		log.Error("cannot open the data folder. Check that the path is a folder mangest can write to", "data", *dataDir, "error", err)
		return 1
	}
	defer func() {
		if err := unlock(); err != nil {
			log.Warn("release the data folder", "error", err)
		}
	}()

	st, err := store.Open(ctx, *dataDir)
	if err != nil {
		log.Error("cannot open the data folder. Check that the path is a folder mangest can write to", "data", *dataDir, "error", err)
		return 1
	}
	defer func() {
		if err := st.Close(); err != nil {
			log.Warn("close database", "error", err)
		}
	}()
	if applied := st.Applied(); len(applied) > 0 {
		log.Info("database schema updated", "migrations", applied)
	}

	if *keyFile == "" {
		defaultKeyPath := filepath.Join(*dataDir, "master.key")
		if _, statErr := os.Stat(defaultKeyPath); errors.Is(statErr, os.ErrNotExist) {
			var hasCreds bool
			if qerr := st.DB().QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM credentials)`).Scan(&hasCreds); qerr != nil {
				log.Error("cannot check stored credentials", "error", qerr)
				return 1
			}
			if hasCreds {
				log.Error("credential master key is missing while encrypted credentials exist in the database; restore master.key or pass --key-file", "path", defaultKeyPath)
				return 1
			}
		}
	}
	masterKey, keyPath, err := secrets.LoadOrCreate(*dataDir, *keyFile)
	if err != nil {
		log.Error("cannot load credential master key", "key_file", *keyFile, "error", err)
		return 1
	}
	log.Info("credential master key ready", "path", keyPath)
	if err := secrets.ValidateDB(ctx, st.DB(), masterKey); err != nil {
		log.Error("cannot decrypt stored credentials with the master key; restore the correct key", "error", err)
		return 1
	}
	creds, err := credentials.New(st.DB(), masterKey)
	if err != nil {
		log.Error("cannot set up credentials", "error", err)
		return 1
	}

	// The data folder's own known-hosts path, never the user's. ssh checks
	// a server's key against that server's own file in the data folder
	// (docs/api-slice-7.md, "Host keys"). Ansible runs in other folders, so
	// paths must be absolute.
	knownHosts, err := filepath.Abs(filepath.Join(*dataDir, "known_hosts"))
	if err != nil {
		log.Error("cannot find the data folder's full path", "data", *dataDir, "error", err)
		return 1
	}
	rps, err := repos.New(st.DB(), repos.Config{DataDir: *dataDir, Credentials: creds, Logger: log})
	if err != nil {
		log.Error("cannot set up repositories. Check that mangest can write to the data folder", "data", *dataDir, "error", err)
		return 1
	}
	// Probe once under the data lock. Runs, repository reads and health
	// share this decision and the checked manager.
	bin, _ := os.Executable()
	isolationCap, manager := startupIsolation(ctx, log, isolationMode, *dataDir, bin)
	var reads *sandbox.Reads
	if manager != nil {
		reads = &sandbox.Reads{DataDir: filepath.Dir(knownHosts), Manager: manager}
	}
	srvs, err := servers.New(st.DB(), servers.Config{DataDir: *dataDir, KnownHostsFile: knownHosts, Files: rps, Credentials: creds, Logger: log, FactsAfterTest: true, RunnerIsolation: isolationMode, Reads: reads})
	if err != nil {
		log.Error("cannot set up servers", "error", err)
		return 1
	}
	// Connection tests after a read of a followed file run in the
	// background. They are stopped on every way out, before the database
	// closes, so no Ansible is left running.
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), runsShutdownTimeout)
		defer cancel()
		if err := srvs.Shutdown(sctx); err != nil {
			log.Warn("not every connection test could be stopped", "error", err)
		}
	}()
	inv, err := inventory.New(st.DB(), inventory.Config{Source: rps, Servers: srvs, Credentials: creds, Timeout: servers.DefaultTestTimeout, RunnerIsolation: isolationMode, Reads: reads})
	if err != nil {
		log.Error("cannot set up reading inventory files", "error", err)
		return 1
	}
	rns, err := runs.New(st.DB(), runs.Config{DataDir: *dataDir, KnownHostsFile: knownHosts, Source: rps, Credentials: creds,
		SeeHostKeys: srvs.SeeHostKeys, RunnerIsolation: isolationMode, Systemd: manager,
		Probe: func() sandbox.Capability { return isolationCap }, EvidenceMaxBytes: evidenceMaxBytes})
	if err != nil {
		log.Error("cannot set up runs. Check that mangest can write to the data folder", "data", *dataDir, "error", err)
		return 1
	}
	// Runs outlive the request that started them, so they are stopped on
	// every way out, before the database closes: Ansible is not left
	// running with nothing to record how it ends, and Recover may have
	// started trying stuck runs again, which use the database.
	runsStopped := false
	stopRuns := func() {
		if runsStopped {
			return
		}
		runsStopped = true
		sctx, cancel := context.WithTimeout(context.Background(), runsShutdownTimeout)
		defer cancel()
		if err := rns.Shutdown(sctx); err != nil {
			log.Warn("not every running run could be stopped and recorded. The next start marks any left running as failed", "error", err)
		}
	}
	defer stopRuns()
	// A run recorded as running was cut off when mangest last stopped.
	// Until it is ended its servers stay busy. Recover first stops what
	// its Ansible left running.
	ended, err := rns.Recover(ctx)
	if len(ended) > 0 {
		log.Warn("runs that were running when mangest last stopped are marked failed", "runs", ended)
	}
	if stuck := rns.StuckRuns(); len(stuck) > 0 {
		log.Warn("mangest could not stop what these runs left running when it last stopped, so they stay running and their servers busy. It tries again every 30 seconds; cancelling a run tries at once",
			"runs", stuck)
	}
	if err != nil {
		log.Error("cannot end the runs left running when mangest last stopped. Check that mangest can write to the data folder", "data", *dataDir, "error", err)
		return 1
	}

	// Behind a proxy every request reaches mangest from loopback, so
	// --public-url forces sign-in as --allow-remote does: otherwise,
	// before any password exists, anyone the proxy lets through
	// acts as the owner and can claim the account without a setup token.
	strictAuth := *allowRemote || *requireAuth || cleanedPublicURL != ""
	authSvc := auth.New(st.DB(), auth.Config{
		RequireAuth:   strictAuth,
		RemoteEnabled: *allowRemote,
	})
	if strictAuth {
		hasPw, err := authSvc.HasPassword(ctx)
		if err != nil {
			log.Error("cannot check user passwords", "error", err)
			return 1
		}
		if !hasPw {
			tok, err := authSvc.InitSetupToken()
			if err != nil {
				log.Error("cannot generate setup token", "error", err)
				return 1
			}
			log.Warn("sign-in is required and no user has a password yet; claim the owner account in the web page with this one-time setup token, or run `mangest set-password --data ...`",
				"setup_token", tok)
		}
	}

	ln, err := listen("tcp", addr)
	if err != nil {
		log.Error("cannot listen. Is another program using that port?", "listen", addr, "error", err)
		return 1
	}
	log.Info("mangest is listening", "version", version, "url", "http://"+ln.Addr().String(), "data", *dataDir)

	schedSvc := schedules.New(st.DB())
	schedSvc.SetLogger(log)
	// docs/api-execution.md, 7 and 10.2: the approved snapshots, swept of
	// what a crash left before any request or run uses them; then the
	// events of what migration 0032 cancelled and held, once. No missed
	// start is caught up.
	revs, err := revisions.New(st.DB(), *dataDir, rps)
	if err != nil {
		log.Error("cannot open the folder of approved revisions", "data", *dataDir, "error", err)
		return 1
	}
	if err := revs.Sweep(ctx, true); err != nil {
		log.Warn("could not clean up the folder of approved revisions; the next start tries again", "error", err)
	}
	if cancelled, held, err := schedSvc.RecordLegacy(ctx); err != nil {
		log.Error("cannot record what the upgrade to bound approvals did", "error", err)
		return 1
	} else if cancelled > 0 || held > 0 {
		log.Warn("approvals now cover the exact code and servers: open requests were cancelled and schedules that need approval are held until someone asks for a fresh review",
			"requests_cancelled", cancelled, "schedules_held", held)
	}
	// A run's link in a webhook: --public-url, else the address mangest
	// listens on (docs/api-slice-7.md, "What is sent").
	linkBase := cleanedPublicURL
	if linkBase == "" {
		linkBase = "http://" + ln.Addr().String()
	}
	webhookSvc := webhooks.New(st.DB(), webhooks.Config{Credentials: creds, AllowLoopback: *allowLoopbackWebhooks,
		PublicURL: linkBase, Version: version, Log: log})
	// docs/api-execution.md, 19: self-review is locked off unless whoever
	// runs mangest allows it; an admin cannot change that through the API.
	approvalSvc := approvals.New(st.DB())
	approvalSvc.AllowSelfReview(*allowSelfReview)
	accessSvc := access.New(st.DB(), access.Config{Identify: authSvc.Identify})
	apiHandler := api.New(api.Config{Version: version, Logger: log,
		RunnerIsolation: api.NewRunnerIsolation(isolationMode, isolationCap),
		Access:          accessSvc,
		Auth:            authSvc,
		AllowRemote:     *allowRemote,
		PublicURL:       cleanedPublicURL,
		SecureCookies:   *secureCookies,
		Projects:        projects.New(st.DB(), projects.Config{}),
		People:          people.New(st.DB(), people.Config{}),
		Audit:           audit.New(st.DB()),
		Tasks:           tasks.New(st.DB(), tasks.Config{Scans: rps, Credentials: creds}),
		Targets:         targets.NewWithReads(rps, isolationMode, reads),
		Tags:            tags.New(st.DB()),
		Credentials:     creds,
		Schedules:       schedSvc,
		Webhooks:        webhookSvc,
		Approvals:       approvalSvc,
		Revisions:       revs,
		Standards: standards.New(st.DB(), standards.Config{
			EvidenceMaxKiB: int(evidenceMaxBytes >> 10),
			Members:        standardsMemberAdapter{access: accessSvc},
		}),
		Servers: srvs, Repos: rps, Inventory: inv, Runs: rns})
	// docs/api-execution.md, 13: a bound start that ended while mangest was
	// down, or as restarted, is taken into account before any start.
	if err := schedSvc.ApplyAllOutcomes(ctx); err != nil {
		log.Warn("could not take the end of every scheduled run into account; each schedule's next start does", "error", err)
	}
	schedCtx, stopSched := context.WithCancel(ctx)
	schedDone := make(chan struct{})
	go func() {
		defer close(schedDone)
		schedSvc.StartLoop(schedCtx, 15*time.Second)
	}()
	pruneDone := make(chan struct{})
	go func() {
		defer close(pruneDone)
		prune(schedCtx, rns, log, time.Duration(*keepLogsDays)*24*time.Hour, time.Duration(*keepArtifactsDays)*24*time.Hour)
	}()
	// The web page answers every path outside /api. Without the tag ui it
	// is one plain page saying how to build it.
	handler := web.HandlerWithOptions(apiHandler, web.Built(), web.Options{
		AllowRemote: *allowRemote,
		PublicURL:   cleanedPublicURL,
	})
	serveErr := api.Serve(ctx, ln, handler, log)
	stopSched()
	<-schedDone
	<-pruneDone
	// Once the HTTP server has stopped, however it stopped.
	stopRuns()
	wctx, wcancel := context.WithTimeout(context.Background(), 5*time.Second)
	_ = webhookSvc.Shutdown(wctx)
	wcancel()
	if serveErr != nil {
		log.Error("the HTTP server stopped", "error", serveErr)
		return 1
	}
	log.Info("mangest stopped")
	return 0
}

// loopbackAddress checks a --listen value and returns the address to bind.
// The host must be one docs/api.md lists, because the API has no login yet.
// Other loopback spellings (127.1.2.3, ::ffff:127.0.0.1) are refused too, so
// the program binds only what the contract promises.
func loopbackAddress(listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", fmt.Errorf("--listen %q is not host:port. Use, for example, --listen 127.0.0.1:8080", listen)
	}
	switch host {
	case "127.0.0.1", "::1":
	case "localhost":
		// Bind 127.0.0.1 rather than resolving the name, so a hosts file
		// that maps localhost elsewhere cannot widen the listener.
		host = "127.0.0.1"
	default:
		return "", fmt.Errorf("--listen %q is refused: the host must be 127.0.0.1, [::1] or localhost, so that only this machine can reach mangest, which has no login yet. Use, for example, --listen 127.0.0.1:%s", listen, port)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 || strings.ContainsAny(port, "+-") {
		return "", fmt.Errorf("--listen %q has no valid port. Use a number from 1 to 65535, for example --listen 127.0.0.1:8080", listen)
	}
	return net.JoinHostPort(host, port), nil
}

func remoteAddress(listen string) (string, error) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", fmt.Errorf("--listen %q is not host:port. Use, for example, --listen 0.0.0.0:8080", listen)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 || strings.ContainsAny(port, "+-") {
		return "", fmt.Errorf("--listen %q has no valid port. Use a number from 1 to 65535, for example --listen 0.0.0.0:8080", listen)
	}
	return net.JoinHostPort(host, port), nil
}

func validatePublicURL(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("--public-url %q is not a valid URL: %w", raw, err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("--public-url %q must start with http:// or https://", raw)
	}
	if u.Host == "" || u.Hostname() == "" {
		return "", fmt.Errorf("--public-url %q must include a host name", raw)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("--public-url %q must be only an origin such as https://mangest.example.com", raw)
	}
	return scheme + "://" + u.Host, nil
}
