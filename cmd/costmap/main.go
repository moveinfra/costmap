// Command costmap lists the resources it can read in the connected cloud accounts with an estimated monthly cost at
// public list prices, in the terminal and in a local web page. What it cannot read or price is shown as "not scanned"
// or "not priced". It only reads. Scans stay on this computer; the only command that sends scan data anywhere is
// "costmap advise".
package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/moveinfra/costmap/docs"
	"github.com/moveinfra/costmap/internal/advice"
	awsp "github.com/moveinfra/costmap/internal/aws"
	"github.com/moveinfra/costmap/internal/awssetup"
	"github.com/moveinfra/costmap/internal/billed"
	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/edition"
	"github.com/moveinfra/costmap/internal/eucompare"
	"github.com/moveinfra/costmap/internal/fake"
	"github.com/moveinfra/costmap/internal/findings"
	"github.com/moveinfra/costmap/internal/fx"
	"github.com/moveinfra/costmap/internal/gcp"
	"github.com/moveinfra/costmap/internal/license"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
	"github.com/moveinfra/costmap/internal/render"
	"github.com/moveinfra/costmap/internal/secrets"
	"github.com/moveinfra/costmap/internal/server"
	"github.com/moveinfra/costmap/internal/staticdemo"
	"github.com/moveinfra/costmap/internal/store"
	"github.com/moveinfra/costmap/internal/upcloud"
	"github.com/moveinfra/costmap/internal/view"
	"github.com/moveinfra/costmap/web"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "0.1.0-dev"

// Exit codes: 0 ok, 1 failure, 2 usage, 3 scan finished with gaps, 4 licence needed.
const (
	exitOK = iota
	exitFail
	exitUsage
	exitGaps
	exitLicence
)

const usage = `CostMap lists the resources it can read in your cloud accounts with an estimated monthly cost at public list
prices. What it cannot read or price is shown as "not scanned" or "not priced". It only reads.

Usage:
  costmap                         open the local page (same as "costmap ui")
  costmap ui [--port N] [--no-open]
  costmap demo [--port N] [--no-open]     open the page with made-up data; no cloud account is contacted
  costmap export-demo [--no-ai] DIR     write that page with its made-up data as static files into a new or empty
                                  DIR; the official build asks Claude Code once for example AI answers about
                                  made-up data unless --no-ai
  costmap accounts list
  costmap accounts add aws --profile NAME [--name LABEL]
  costmap accounts add upcloud [--name LABEL] [--token-env VAR]
  costmap accounts add gcp --project PROJECT_ID [--credentials KEY_FILE] [--quota-project PROJECT_ID] [--name LABEL]
                                  Google Cloud: Application Default Credentials (gcloud auth
                                  application-default login), or a service-account key file
  costmap accounts set ID [--quota-project PROJECT_ID] [--cost-explorer on|off] [--billing-table TABLE]
                                  Google Cloud: change the quota project of an account ("" for the default).
                                  CostMap Pro: read what AWS billed from Cost Explorer on each scan (off by
                                  default; about $0.02 per scan, billed by AWS), or what Google billed from
                                  the Cloud Billing export table PROJECT.DATASET.TABLE in BigQuery ("" for off)
  costmap accounts remove ID
  costmap scan [--account ID] [--metrics all|cost|off] [--regions a,b] [--refresh-prices]
  costmap tree [--currency EUR|USD|native] [--account ID] [--depth N] [--show-free] [--no-color]
  costmap findings [--currency EUR|USD|native]
                                  without --currency: the saved setting, else the accounts' own currency when
                                  they all share one, else EUR. native: each account in its own currency,
                                  and one total per currency when the accounts do not share one
  costmap compare [--currency EUR|USD|native] [--format text|json|csv]
                                  the AWS resources of the latest scans next to their nearest equivalents on
                                  UpCloud, Hetzner, Scaleway and OVHcloud, at the list prices of the EU Cloud
                                  Price Index built into CostMap (nothing is fetched)
  costmap json                    export the latest scans: the tree and the scans, as "Export JSON" of the page
  costmap csv | lines             export one row per cost line, as CSV or as JSON
  costmap billed [--account ID]   CostMap Pro: what the providers billed this month so far and last month,
                                  next to CostMap's estimate, by service
  costmap advise [--no-redact] [--model ID] [--yes]     CostMap Pro: ask the AI advisor about the latest scans
  costmap license show | install KEY | remove     show the edition and plan; keys are for CostMap Pro
  costmap policy [gcp|billed]     print the read-only AWS policy CostMap needs, with "gcp" the read-only
                                  Google Cloud role, for "gcloud iam roles create", or with "billed" the
                                  optional AWS statement for the billed amounts of CostMap Pro
  costmap version

All amounts are estimates at public list prices unless marked "billed". Scans stay on this computer. The only
command that sends scan data anywhere is "costmap advise", which sends a summary to the AI service and asks first
unless --yes is given ("costmap export-demo" sends only the made-up demo data).
`

type app struct {
	st       *store.Store
	cacheDir string
	provs    map[string]provider.Provider
	ed       edition.Edition // the open edition, or CostMap Pro in the official build (edition_*.go)
	demo     bool
	inApp    bool                               // "costmap ui --app": the page of the Mac app (see deps)
	check    *server.CheckSecrets               // holds a token in memory while the page checks it; nil in the demo
	in       io.Reader                          // where prompts read their answer; os.Stdin outside tests
	rates    func(ctx context.Context) fx.Rates // the EUR/USD rate; tests replace it
}

// gcpProjectRE is a Google Cloud project id, with the domain prefix of older projects (the rule of the server).
var gcpProjectRE = regexp.MustCompile(`^([a-z0-9][a-z0-9.-]{0,60}[a-z0-9]:)?[a-z][a-z0-9-]{4,28}[a-z0-9]$`)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, out, errw io.Writer) int {
	cmd := "ui"
	if len(args) > 0 {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "help", "-h", "--help":
		fmt.Fprint(out, usage)
		return exitOK
	case "version", "--version":
		fmt.Fprintln(out, "costmap", version)
		return exitOK
	case "policy":
		if len(args) > 0 && args[0] == "gcp" {
			fmt.Fprint(out, docs.GCPPermissions)
			return exitOK
		}
		if len(args) > 0 && args[0] == "billed" {
			fmt.Fprint(out, docs.IAMPolicyBilled)
			return exitOK
		}
		fmt.Fprint(out, docs.IAMPolicy)
		return exitOK
	case "demo":
		return cmdDemo(args, out, errw)
	case "export-demo":
		return cmdExportDemo(args, out, errw)
	}
	a, err := open("", false)
	if err != nil {
		fmt.Fprintln(errw, "costmap:", err)
		return exitFail
	}
	switch cmd {
	case "ui", "serve":
		return a.cmdUI(args, out, errw)
	case "accounts":
		return a.cmdAccounts(args, out, errw)
	case "scan":
		return a.cmdScan(args, out, errw)
	case "tree":
		return a.cmdTree(args, out, errw)
	case "findings":
		return a.cmdFindings(args, out, errw)
	case "json", "csv", "lines":
		return a.cmdExport(cmd, args, out, errw)
	case "compare":
		return a.cmdCompare(args, out, errw)
	case "billed":
		return a.cmdBilled(args, out, errw)
	case "advise":
		return a.cmdAdvise(args, out, errw)
	case "license", "licence":
		return a.cmdLicense(args, out, errw)
	}
	fmt.Fprintf(errw, "costmap: unknown command %q\n\n%s", cmd, usage)
	return exitUsage
}

// open prepares the store, providers and edition. dir overrides the data directory (used by the demo).
//
// With demo set, nothing that touches a real account is wired in: the only provider is the made-up one, the edition
// has no advisor, and the price and rate cache lives inside dir. The demo therefore cannot connect an AWS profile, cannot
// take an UpCloud token and never reads the OS keychain.
func open(dir string, demo bool) (*app, error) {
	if dir == "" {
		if env := os.Getenv("COSTMAP_HOME"); env != "" {
			dir = env
		} else {
			base, err := os.UserConfigDir()
			if err != nil {
				return nil, fmt.Errorf("cannot find the configuration directory: %w", err)
			}
			dir = filepath.Join(base, "costmap")
		}
	}
	st, err := store.Open(dir)
	if err != nil {
		return nil, err
	}
	secrets.SetDir(st.Dir())
	cache := filepath.Join(st.Dir(), "cache")
	if base, err := os.UserCacheDir(); err == nil && os.Getenv("COSTMAP_HOME") == "" {
		cache = filepath.Join(base, "costmap")
	}
	a := &app{st: st, cacheDir: cache, demo: demo, in: os.Stdin}
	a.ed = newEdition(edition.Options{DataDir: st.Dir(), Demo: demo, Version: version, Identify: a.identify, Secret: a.secret})
	a.rates = func(ctx context.Context) fx.Rates { return fx.Load(ctx, a.cacheDir) }
	if demo {
		a.cacheDir = filepath.Join(st.Dir(), "cache")
		a.provs = map[string]provider.Provider{fake.ID: fake.New()}
		// Belt and braces: should anything in the demo ever store a secret, it goes into the temporary directory that
		// is deleted on exit, not into the OS keychain where it would outlive the demo.
		_ = secrets.EnableFile()
		return a, nil
	}
	// One holder on both sides: the page parks a secret that is being checked in memory (an UpCloud token, an AWS
	// secret access key, a Google service-account key), and the providers resolve it there. Every other reference
	// goes to the secret store as before.
	a.check = server.NewCheckSecrets()
	a.provs = map[string]provider.Provider{
		"aws":     awsp.New(cache, a.check.Get),
		"upcloud": upcloud.New(a.check.Get),
		"gcp":     gcp.New(cache, a.check.Get),
		fake.ID:   fake.New(),
	}
	return a, nil
}

func (a *app) plan() license.Plan { return a.ed.Plan(context.Background()) }

// identify checks an account's credentials with its provider, for an edition that needs to know which cloud account
// it is (edition.Options.Identify). The providers are looked up when it is called, so tests can replace them.
func (a *app) identify(ctx context.Context, acct config.Account) (provider.Identity, error) {
	p, ok := a.provs[acct.Provider]
	if !ok {
		return provider.Identity{}, fmt.Errorf("provider %q is not available here", acct.Provider)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	return p.Check(ctx, acct)
}

// secret resolves the secret reference of a token provider as the providers do (upcloud.New(a.check.Get)), for an
// edition that reads billed amounts.
func (a *app) secret(ref string) (string, error) {
	if a.check != nil {
		return a.check.Get(ref)
	}
	return secrets.Get(ref)
}

// secretOf returns the stored secret of an account, to remove it from error texts. It is empty for an account
// without one (AWS, demo) and when the secret cannot be read; the scan then reports that itself.
func (a *app) secretOf(acct config.Account) string {
	if acct.SecretRef == "" {
		return ""
	}
	get := secrets.Get
	if a.check != nil {
		get = a.check.Get
	}
	v, err := get(acct.SecretRef)
	if err != nil {
		return ""
	}
	return v
}

// deps wires the page. In the demo the edition has no advisor, and the page gets no list of this machine's AWS
// profiles.
func (a *app) deps() server.Deps {
	d := server.Deps{
		Store:          a.st,
		Providers:      a.provs,
		Edition:        a.ed,
		Rates:          a.rates,
		Policy:         docs.IAMPolicy,
		GCPPermissions: docs.GCPPermissions,
		Version:        version,
		Now:            time.Now,
		OnScan:         func(s *model.Scan) { findings.Annotate(s, time.Now()) },
		Checked:        findings.CheckedFor,
	}
	if a.check != nil {
		d.CheckSecrets = a.check
	}
	if !a.demo {
		d.AWSProfiles = awsp.ListProfiles
		// The automatic ways run this computer's AWS and Google Cloud tools for the page (the AWS stack set-up, the
		// gcloud sign-in). Only the Mac app offers them; in a browser the page connects accounts the manual way,
		// with a key the user pastes, and those routes answer 404.
		if a.inApp {
			d.App = true
			d.AWSSetup = awssetup.New()
			d.GCPLogin = gcp.NewLogin()
			if gp, ok := a.provs["gcp"].(*gcp.Provider); ok {
				d.GCPProjects = gp.Projects
			}
		}
	}
	return d
}

func signalContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

func (a *app) cmdUI(args []string, out, errw io.Writer) int {
	fs := flag.NewFlagSet("ui", flag.ContinueOnError)
	fs.SetOutput(errw)
	port := fs.Int("port", 8585, "port on 127.0.0.1 (0 picks a free one)")
	noOpen := fs.Bool("no-open", false, "do not open the browser")
	inApp := fs.Bool("app", false, "run as the page of the Mac app (set by CostMap.app)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		return unexpected(errw, "ui", fs.Arg(0))
	}
	a.inApp = *inApp
	srv := server.New(a.deps())
	url, err := srv.Listen(fmt.Sprintf("127.0.0.1:%d", *port))
	if err != nil {
		fmt.Fprintln(errw, "costmap:", err)
		return exitFail
	}
	fmt.Fprintln(out, "CostMap is running on this computer only.")
	fmt.Fprintln(out, "Open this link once (it signs this browser in):")
	fmt.Fprintln(out, "  "+url)
	fmt.Fprintln(out, "Press Ctrl+C to stop.")
	if !*noOpen {
		openBrowser(url)
	}
	ctx, cancel := signalContext()
	defer cancel()
	if err := srv.Serve(ctx); err != nil {
		fmt.Fprintln(errw, "costmap:", err)
		return exitFail
	}
	return exitOK
}

func cmdDemo(args []string, out, errw io.Writer) int {
	dir, err := os.MkdirTemp("", "costmap-demo-")
	if err != nil {
		fmt.Fprintln(errw, "costmap:", err)
		return exitFail
	}
	defer os.RemoveAll(dir)
	a, err := open(dir, true)
	if err != nil {
		fmt.Fprintln(errw, "costmap:", err)
		return exitFail
	}
	if err := a.seedDemo(); err != nil {
		fmt.Fprintln(errw, "costmap:", err)
		return exitFail
	}
	fmt.Fprintln(out, "Demo data: three made-up accounts. Nothing here is real, no cloud account is contacted and nothing is kept.")
	return a.cmdUI(args, out, errw)
}

// cmdExportDemo writes the page of "costmap demo" with its data as static files into a new or empty directory: the
// demo of the website, which runs without a CostMap process (see internal/staticdemo). The data is that of "costmap
// demo": the same made-up accounts, earlier scans and findings, read through the same handlers.
func cmdExportDemo(args []string, out, errw io.Writer) int {
	fs := flag.NewFlagSet("export-demo", flag.ContinueOnError)
	fs.SetOutput(errw)
	noAI := fs.Bool("no-ai", false, "store no example answer of the AI review (the demo then shows it as locked)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() != 1 || fs.Arg(0) == "" {
		fmt.Fprintln(errw, "usage: costmap export-demo [--no-ai] DIR")
		return exitUsage
	}
	var examples examplesFunc
	if !*noAI {
		var line string
		examples, line = demoExamples()
		fmt.Fprintln(out, line)
	}
	sum, err := exportDemo(context.Background(), fs.Arg(0), nil, examples, out)
	if err != nil {
		fmt.Fprintln(errw, "costmap:", err)
		return exitFail
	}
	day := sum.ScanTime
	if t, err := time.Parse(time.RFC3339, sum.ScanTime); err == nil {
		day = t.UTC().Format("2006-01-02")
	}
	fmt.Fprintf(out, "Wrote the demo to %s: %d files, %d bytes; %d resources and %d accounts, made-up scans of %s.\n",
		fs.Arg(0), sum.Files, sum.Bytes, sum.Resources, sum.Accounts, day)
	if sum.FXRate > 0 {
		fmt.Fprintf(out, "Amounts are converted at 1 EUR = %.4f USD, the ECB reference rate of %s.\n", sum.FXRate, sum.FXDate)
	}
	return exitOK
}

// examplesFunc writes the stored example answers of the AI review of the website demo (CostMap Pro only; see
// demoExamples in edition_*.go).
type examplesFunc func(ctx context.Context, scans []*model.Scan, rates fx.Rates, log io.Writer) map[string]staticdemo.Example

// exportDemo seeds a temporary demo store exactly as "costmap demo" does and writes the bundle into dir. rates
// replaces the ECB rate (tests); nil reads it as the demo does. examples, when not nil, writes the stored example
// answers of the AI review; log gets one line per example.
func exportDemo(ctx context.Context, dir string, rates func(context.Context) fx.Rates, examples examplesFunc, log io.Writer) (staticdemo.Summary, error) {
	if err := staticdemo.Ready(dir); err != nil {
		return staticdemo.Summary{}, err
	}
	tmp, err := os.MkdirTemp("", "costmap-demo-")
	if err != nil {
		return staticdemo.Summary{}, err
	}
	defer os.RemoveAll(tmp)
	a, err := demoApp(ctx, tmp, rates)
	if err != nil {
		return staticdemo.Summary{}, err
	}
	var stored map[string]staticdemo.Example
	if examples != nil {
		stored = examples(ctx, a.st.LatestScans(), a.rates(ctx), log)
	}
	return staticdemo.Write(ctx, dir, staticdemo.Options{Page: web.FS, API: server.New(a.deps()), Made: time.Now(), Examples: stored})
}

// demoApp is the app of "costmap demo" in the data directory dir, with the made-up accounts and scans stored. The
// rate is read once, so that every answer of an export is converted with the same one.
func demoApp(ctx context.Context, dir string, rates func(context.Context) fx.Rates) (*app, error) {
	a, err := open(dir, true)
	if err != nil {
		return nil, err
	}
	if rates != nil {
		a.rates = rates
	}
	r := a.rates(ctx)
	a.rates = func(context.Context) fx.Rates { return r }
	if err := a.seedDemo(); err != nil {
		return nil, err
	}
	return a, nil
}

// seedDemo stores the three made-up accounts with one scan of each and a few made-up earlier scans (fake.Earlier).
func (a *app) seedDemo() error {
	cfg := a.st.Config()
	cfg.Accounts = append([]config.Account(nil), fake.DemoAccounts...)
	if err := a.st.SaveConfig(cfg); err != nil {
		return err
	}
	for _, acct := range cfg.Accounts {
		scan, err := a.provs[fake.ID].Scan(context.Background(), acct, provider.Options{Metrics: "all", Billed: true}, nil)
		if err != nil {
			return err
		}
		findings.Annotate(scan, time.Now())
		// A few made-up earlier scans, so that the charts over time have something to show.
		for _, old := range fake.Earlier(scan) {
			findings.Annotate(old, old.Finished)
			if err := a.st.SaveScan(old); err != nil {
				return err
			}
		}
		if err := a.st.SaveScan(scan); err != nil {
			return err
		}
	}
	return nil
}

func openBrowser(url string) {
	var c *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		c = exec.Command("open", url)
	case "windows":
		c = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		c = exec.Command("xdg-open", url)
	}
	_ = c.Start()
}

func newID(prefix string) string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return prefix + "-" + hex.EncodeToString(b)
}

func (a *app) cmdAccounts(args []string, out, errw io.Writer) int {
	if len(args) == 0 {
		args = []string{"list"}
	}
	cfg := a.st.Config()
	switch args[0] {
	case "list":
		if len(cfg.Accounts) == 0 {
			fmt.Fprintln(out, "No account connected yet. Add one with: costmap accounts add aws --profile NAME")
			return exitOK
		}
		for _, ac := range cfg.Accounts {
			src := ac.AWSProfile
			if ac.AWSAccessKeyID != "" {
				src = "access key " + awsp.MaskKeyID(ac.AWSAccessKeyID)
			}
			switch ac.Provider {
			case "upcloud":
				src = strings.SplitN(ac.SecretRef, ":", 2)[0]
			case "gcp":
				src = ac.GCPProject
			}
			fmt.Fprintf(out, "%-16s %-8s %-24s %s\n", ac.ID, ac.Provider, ac.Name, src)
		}
		return exitOK
	case "remove":
		if len(args) != 2 {
			fmt.Fprintln(errw, "usage: costmap accounts remove ID")
			return exitUsage
		}
		kept := cfg.Accounts[:0]
		found := false
		var refs []string
		for _, ac := range cfg.Accounts {
			if ac.ID == args[1] {
				found = true
				refs = append(refs, ac.SecretRef)
				continue
			}
			kept = append(kept, ac)
		}
		if !found {
			fmt.Fprintf(errw, "costmap: no account with id %q\n", args[1])
			return exitFail
		}
		cfg.Accounts = kept
		if err := a.st.SaveConfig(cfg); err != nil {
			fmt.Fprintln(errw, "costmap:", err)
			return exitFail
		}
		// The stored token goes too, wherever it is kept (keychain or secrets file). A token that comes from an
		// environment variable is not CostMap's to delete; DeleteRef leaves it alone.
		for _, ref := range refs {
			if err := secrets.DeleteRef(ref); err != nil {
				fmt.Fprintf(errw, "costmap: account %s was removed, but its stored token could not be deleted: %v\n", args[1], err)
				return exitFail
			}
		}
		fmt.Fprintln(out, "Removed", args[1])
		return exitOK
	case "set":
		return a.accountSet(args[1:], cfg, out, errw)
	case "add":
		if len(args) < 2 {
			fmt.Fprintln(errw, "usage: costmap accounts add aws|upcloud|gcp ...")
			return exitUsage
		}
		return a.accountAdd(args[1], args[2:], cfg, out, errw)
	}
	fmt.Fprintln(errw, "usage: costmap accounts list|add|set|remove")
	return exitUsage
}

func (a *app) accountAdd(prov string, args []string, cfg config.File, out, errw io.Writer) int {
	fs := flag.NewFlagSet("accounts add", flag.ContinueOnError)
	fs.SetOutput(errw)
	profile := fs.String("profile", "", "AWS profile name from the shared AWS config")
	name := fs.String("name", "", "label for this account")
	tokenEnv := fs.String("token-env", "", "UpCloud: read the API token from this environment variable at every scan instead of storing it")
	project := fs.String("project", "", "Google Cloud: the project id to scan")
	credentials := fs.String("credentials", "", "Google Cloud: path of a service-account key file (default: Application Default Credentials)")
	quota := fs.String("quota-project", "", "Google Cloud: the project requests with user credentials are counted against (default: the ADC quota project, else --project)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	// The account limit first, so that nobody pastes a token for an account that cannot be added. The edition has
	// the last word below, once the credentials have been checked.
	if err := edition.AccountLimit(a.plan(), config.Account{Provider: prov}, cfg.Accounts, a.ed.LimitHint()); err != nil {
		fmt.Fprintln(errw, "costmap:", err)
		return exitLicence
	}
	acct := config.Account{Provider: prov, Name: *name}
	token := "" // the secret of this attempt, kept only to remove it from an error text
	switch prov {
	case "aws":
		if *profile == "" {
			fmt.Fprintln(errw, "usage: costmap accounts add aws --profile NAME [--name LABEL]")
			return exitUsage
		}
		acct.ID, acct.AWSProfile = newID("aws"), *profile
		if acct.Name == "" {
			acct.Name = "AWS " + *profile
		}
	case "upcloud":
		acct.ID = newID("upcloud")
		if acct.Name == "" {
			acct.Name = "UpCloud"
		}
		if *tokenEnv != "" {
			acct.SecretRef = "env:" + *tokenEnv
			token = strings.TrimSpace(os.Getenv(*tokenEnv))
		} else {
			token = readSecret(a.in, errw, "Paste the UpCloud API token and press Enter. "+tokenStorageSentence(secrets.Backend(), a.st.Dir()))
			if token == "" {
				fmt.Fprintln(errw, "costmap: no token given")
				return exitFail
			}
			ref, err := secrets.Put("upcloud-"+acct.ID, token)
			if err != nil {
				fmt.Fprintln(errw, "costmap: could not store the token:", secrets.Redact(err.Error(), token))
				return exitFail
			}
			acct.SecretRef = ref
		}
	case "gcp":
		if !gcpProjectRE.MatchString(*project) || (*quota != "" && !gcpProjectRE.MatchString(*quota)) {
			fmt.Fprintln(errw, "usage: costmap accounts add gcp --project PROJECT_ID [--credentials KEY_FILE] [--quota-project PROJECT_ID] [--name LABEL]")
			return exitUsage
		}
		acct.ID, acct.GCPProject, acct.GCPQuotaProject = newID("gcp"), *project, *quota
		if *credentials != "" {
			abs, err := filepath.Abs(*credentials)
			if err != nil {
				fmt.Fprintln(errw, "costmap: --credentials:", err)
				return exitUsage
			}
			acct.GCPCredentials = abs
		}
		if acct.Name == "" {
			acct.Name = "Google Cloud " + *project
		}
		for _, ac := range cfg.Accounts {
			if ac.Provider == "gcp" && ac.GCPProject == *project {
				fmt.Fprintf(errw, "costmap: project %s is already connected as %s\n", *project, ac.ID)
				return exitFail
			}
		}
	default:
		fmt.Fprintf(errw, "costmap: unknown provider %q (aws, upcloud, gcp)\n", prov)
		return exitUsage
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// forget deletes the token stored a moment ago when the account is not kept after all (keychain or secrets file;
	// an "env:" reference is left alone).
	forget := func() {
		if err := secrets.DeleteRef(acct.SecretRef); err != nil {
			fmt.Fprintln(errw, "costmap: the token stored for this attempt could not be deleted:", err)
		}
	}
	p, ok := a.provs[prov]
	if !ok {
		forget()
		fmt.Fprintf(errw, "costmap: provider %q is not available here\n", prov)
		return exitFail
	}
	id, err := p.Check(ctx, acct)
	if err != nil {
		forget()
		// A second layer, the one the access check of the page has too: should a provider ever put the token
		// into its error, it does not reach the terminal.
		fmt.Fprintln(errw, "costmap: could not sign in:", secrets.Redact(err.Error(), token))
		return exitFail
	}
	if err := a.ed.CheckAdd(ctx, acct, id, cfg.Accounts); err != nil {
		forget()
		fmt.Fprintln(errw, "costmap:", err)
		if edition.IsRefusal(err) {
			return exitLicence
		}
		return exitFail
	}
	cfg.Accounts = append(cfg.Accounts, acct)
	if err := a.st.SaveConfig(cfg); err != nil {
		forget()
		fmt.Fprintln(errw, "costmap:", err)
		return exitFail
	}
	fmt.Fprintf(out, "Connected %s (%s, %s) as %s\n", acct.Name, prov, id.CloudID, acct.ID)
	if id.Principal != "" {
		fmt.Fprintln(out, "Signed in as", id.Principal)
	}
	for _, w := range id.Warnings {
		fmt.Fprintln(out, "Note:", w)
	}
	fmt.Fprintln(out, "Next: costmap scan")
	return exitOK
}

func (a *app) cmdScan(args []string, out, errw io.Writer) int {
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	fs.SetOutput(errw)
	only := fs.String("account", "", "scan only this account id")
	metrics := fs.String("metrics", "", "all, cost or off (default: the saved setting, else all)")
	regions := fs.String("regions", "", "comma-separated regions (default: all enabled)")
	refresh := fs.Bool("refresh-prices", false, "ignore cached prices")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		return unexpected(errw, "scan", fs.Arg(0))
	}
	cfg := a.st.Config()
	opt := provider.Options{Metrics: cfg.Settings.Metrics, Regions: cfg.Settings.Regions, RefreshPrices: *refresh, Billed: true}
	if *metrics != "" {
		opt.Metrics = *metrics
	}
	if opt.Metrics == "" {
		opt.Metrics = "all"
	}
	if opt.Metrics != "all" && opt.Metrics != "cost" && opt.Metrics != "off" {
		fmt.Fprintln(errw, "costmap: --metrics must be all, cost or off")
		return exitUsage
	}
	if *regions != "" {
		opt.Regions = strings.Split(*regions, ",")
	}
	if len(cfg.Accounts) == 0 {
		fmt.Fprintln(errw, "No account to scan. Add one with: costmap accounts add aws --profile NAME")
		return exitFail
	}
	if *only != "" && !hasAccount(cfg.Accounts, *only) {
		fmt.Fprintf(errw, "costmap: no account with id %q\n", *only)
		return exitFail
	}
	// The plan's account limit holds for scanning as it does on the page: accounts beyond it keep their data but are
	// not scanned.
	plan := a.plan()
	locked := license.LockedAccounts(cfg.Accounts, plan.MaxAccounts)
	latest := map[string]string{} // the cloud id of each account's latest stored scan, for the edition
	for _, s := range a.st.LatestScans() {
		if s != nil {
			latest[s.AccountID] = s.CloudID
		}
	}
	ctx, cancel := signalContext()
	defer cancel()
	scanned, gaps, failed, skipped, refused := 0, 0, 0, 0, 0
	for _, acct := range cfg.Accounts {
		if *only != "" && acct.ID != *only {
			continue
		}
		if ctx.Err() != nil {
			break // cancelled: the accounts that are left are not started
		}
		if locked[acct.ID] {
			fmt.Fprintf(errw, "%s: not scanned. %s\n", clean(acct.Name), edition.LimitText(plan))
			skipped++
			continue
		}
		if err := a.ed.CheckScan(ctx, acct, provider.Identity{CloudID: latest[acct.ID]}); err != nil {
			fmt.Fprintf(errw, "%s: not scanned. %s\n", clean(acct.Name), clean(err.Error()))
			skipped++
			refused++
			continue
		}
		p, ok := a.provs[acct.Provider]
		if !ok {
			fmt.Fprintf(errw, "%s: unknown provider %q\n", acct.Name, acct.Provider)
			failed++
			continue
		}
		fmt.Fprintf(errw, "Scanning %s ...\n", clean(acct.Name))
		// The second layer of the access check, for everything a scan says about a failure: the token of the
		// account is removed from progress messages, from the error of a failed scan and from the "not scanned"
		// entries before they are printed or stored.
		secret := a.secretOf(acct)
		scan, err := p.Scan(ctx, acct, opt, func(e provider.Event) {
			if e.Status == "denied" || e.Status == "failed" || (e.Status == "skipped" && strings.HasPrefix(e.Message, "Enable the ")) {
				fmt.Fprintf(errw, "  %s: %s %s\n", clean(e.Scope), e.Status, clean(secrets.Redact(e.Message, secret)))
			}
		})
		if ctx.Err() != nil {
			break // a partial result of a cancelled scan is not saved
		}
		if err != nil {
			fmt.Fprintf(errw, "%s: scan failed: %s\n", clean(acct.Name), clean(secrets.Redact(err.Error(), secret)))
			failed++
			continue
		}
		// Billed vs estimate (CostMap Pro): what the provider billed, where the account allows the read.
		if b := a.ed.Billed(); b != nil {
			b.Read(ctx, acct, scan, func(e provider.Event) {
				if e.Status == "denied" || e.Status == "failed" {
					fmt.Fprintf(errw, "  %s: %s %s\n", clean(e.Scope), e.Status, clean(secrets.Redact(e.Message, secret)))
				}
			})
			if ctx.Err() != nil {
				break
			}
		}
		server.RedactScan(scan, secret)
		findings.Annotate(scan, time.Now())
		if err := a.st.SaveScan(scan); err != nil {
			fmt.Fprintln(errw, "costmap:", err)
			return exitFail
		}
		scanned++
		gaps += len(scan.Gaps)
		fmt.Fprintf(errw, "  %d resources, %d not scanned\n", len(scan.Resources), len(scan.Gaps))
	}
	if skipped > refused {
		if plan.Problem != "" {
			fmt.Fprintln(errw, "Stored licence key not accepted:", plan.Problem)
		}
		fmt.Fprintln(errw, a.ed.LimitHint())
	}
	if ctx.Err() != nil {
		// The same words as the page: a cancelled scan is not a failed one, but it is not a finished one either.
		fmt.Fprintln(errw, "Scan cancelled. Accounts that had not finished keep their previous scan.")
		return exitFail
	}
	if failed > 0 {
		return exitFail
	}
	if scanned == 0 {
		return exitLicence // every requested account is beyond the plan's limit or refused by the edition
	}
	if skipped > 0 {
		fmt.Fprintf(out, "Scan finished for %d of %d accounts. Show it with: costmap tree\n", scanned, scanned+skipped)
	} else {
		fmt.Fprintln(out, "Scan finished. Show it with: costmap tree")
	}
	if gaps > 0 {
		return exitGaps
	}
	return exitOK
}

// viewOptions loads the EUR/USD rate and returns the options of the view for a --currency value. An empty currency
// means the saved setting, else the rule the local page uses too (view.DisplayCurrency: the accounts' own currency
// when all scans share one, else EUR). "native" shows each account in its own currency.
func (a *app) viewOptions(scans []*model.Scan, currency, account string) view.Options {
	currency = strings.TrimSpace(currency)
	if currency == "" {
		currency = view.DisplayCurrency(a.st.Config().Settings.Currency, scans)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return view.Options{Currency: currency, Rates: a.rates(ctx), Account: account}
}

// build builds the view of the latest scans. The rate is returned so that a caller converts single amounts with
// the same rate as the view.
func (a *app) build(currency, account string) (*view.Tree, fx.Rates) {
	scans := a.st.LatestScans()
	opt := a.viewOptions(scans, currency, account)
	return view.Build(scans, opt), opt.Rates
}

func (a *app) tree(currency, account string) *view.Tree {
	t, _ := a.build(currency, account)
	return t
}

// currencyFlag checks a --currency value: EUR, USD or native in any case, or empty for the saved setting. Anything
// else would give a tree in which no account can be converted and the total reads 0.00. It returns "EUR", "USD",
// "native" (view.NativeCurrency) or "".
func currencyFlag(v string) (string, bool) {
	c := strings.ToUpper(strings.TrimSpace(v))
	switch c {
	case "", "EUR", "USD":
		return c, true
	case strings.ToUpper(view.NativeCurrency):
		return view.NativeCurrency, true
	}
	return "", false
}

func badCurrency(errw io.Writer, cmd, v string) int {
	fmt.Fprintf(errw, "costmap %s: --currency must be EUR, USD or native, not %q\n", cmd, v)
	return exitUsage
}

// unexpected reports an argument a command does not take.
func unexpected(errw io.Writer, cmd, arg string) int {
	fmt.Fprintf(errw, "costmap %s: unexpected argument %q\n", cmd, arg)
	return exitUsage
}

func hasAccount(accounts []config.Account, id string) bool {
	for _, ac := range accounts {
		if ac.ID == id {
			return true
		}
	}
	return false
}

// clean makes text that comes from a cloud API (names, evidence) safe for a terminal, with the rule of the tree.
func clean(s string) string { return render.Clean(s) }

// amountText prints an amount as the tree does ("€5.00", "$1,234.57", "<$0.01"), so that "costmap findings" and
// "costmap tree" show one amount the same way.
func amountText(m model.Micros, currency string) string { return render.Amount(m, currency) }

// costText prints the advisor's estimated cost in US dollars. Amounts under one cent keep four decimals (a Haiku run
// costs a fraction of a cent and must not read "$0.00"); zero means the advisor has no list price for the model.
func costText(usd float64) string {
	switch {
	case usd <= 0:
		return "not known for this model"
	case usd < 0.00005:
		return "less than $0.0001"
	case usd < 0.01:
		return fmt.Sprintf("$%.4f", usd)
	}
	return fmt.Sprintf("$%.2f", usd)
}

func isTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// stty runs stty against the given terminal. stty works on its standard input, and os/exec connects a command without
// one to the null device, so the terminal has to be handed over explicitly.
func stty(tty *os.File, args ...string) ([]byte, error) {
	c := exec.Command("stty", args...)
	c.Stdin = tty
	return c.Output()
}

// parseSttySize reads the columns from the "rows columns" answer of "stty size".
func parseSttySize(out string) (int, bool) {
	var rows, cols int
	if _, err := fmt.Sscanf(out, "%d %d", &rows, &cols); err != nil || cols <= 0 {
		return 0, false
	}
	return cols, true
}

// termWidth is the width of the terminal the output goes to: 0 when standard output is not a terminal (no
// truncation), else COLUMNS, else what stty reports for standard output, else 80.
func termWidth() int {
	if !isTerminal(os.Stdout) {
		return 0
	}
	if c := os.Getenv("COLUMNS"); c != "" {
		var n int
		if _, err := fmt.Sscanf(c, "%d", &n); err == nil && n > 0 {
			return n
		}
	}
	// Standard output, not standard input: it is the terminal being written to, and it is one even when the input is
	// piped. Other character devices such as the null device make stty fail, and the width stays 80.
	if o, err := stty(os.Stdout, "size"); err == nil {
		if cols, ok := parseSttySize(string(o)); ok {
			return cols
		}
	}
	return 80
}

// useColor decides on colours: only on a terminal (width above 0), not with --no-color, not when NO_COLOR is set to
// anything and not on a terminal that says it cannot (TERM=dumb).
func useColor(width int, noColor bool, getenv func(string) string) bool {
	return width > 0 && !noColor && getenv("NO_COLOR") == "" && getenv("TERM") != "dumb"
}

// tokenStorageSentence says where a pasted token will be kept, from the backend that is active right now.
func tokenStorageSentence(backend, dataDir string) string {
	if backend == secrets.BackendFile {
		return "It is stored in the secrets file " + filepath.Join(dataDir, secrets.FileName) + " (mode 0600), because that file exists."
	}
	return "It is stored in the system keychain, not in the CostMap config file."
}

// readSecret prints the prompt and reads one line from in without ever printing it back. When in is a terminal, the
// terminal's echo is switched off for the read so that the pasted secret does not stay on screen; if that is not
// possible, the prompt says that the secret is visible. It returns the trimmed line, "" when nothing was given.
func readSecret(in io.Reader, errw io.Writer, prompt string) string {
	restore := func() {}
	if f, ok := in.(*os.File); ok && isTerminal(f) {
		if _, err := stty(f, "-echo"); err == nil {
			prompt += " It is not shown while you paste it."
			// Ctrl+C during the read must not leave the terminal without echo.
			sig := make(chan os.Signal, 1)
			done := make(chan struct{})
			signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
			go func() {
				select {
				case <-sig:
					_, _ = stty(f, "echo")
					fmt.Fprintln(errw)
					os.Exit(130)
				case <-done:
				}
			}()
			restore = func() {
				signal.Stop(sig)
				close(done)
				_, _ = stty(f, "echo")
				fmt.Fprintln(errw) // the Enter key was not echoed either
			}
		} else {
			prompt += " It is visible on screen while you paste it."
		}
	}
	fmt.Fprintln(errw, prompt)
	line, _ := bufio.NewReader(in).ReadString('\n')
	restore()
	return strings.TrimSpace(line)
}

func (a *app) cmdTree(args []string, out, errw io.Writer) int {
	fs := flag.NewFlagSet("tree", flag.ContinueOnError)
	fs.SetOutput(errw)
	currency := fs.String("currency", "", "EUR, USD or native (default: the saved setting, else the accounts' own currency when they share one, else EUR)")
	account := fs.String("account", "", "only this account id")
	depth := fs.Int("depth", 0, "levels to print (0 = all)")
	showFree := fs.Bool("show-free", false, "also list things that cost nothing by design")
	noColor := fs.Bool("no-color", false, "no colours")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		return unexpected(errw, "tree", fs.Arg(0))
	}
	cur, ok := currencyFlag(*currency)
	if !ok {
		return badCurrency(errw, "tree", *currency)
	}
	if *account != "" && !hasAccount(a.st.Config().Accounts, *account) {
		fmt.Fprintf(errw, "costmap: no account with id %q\n", *account)
		return exitFail
	}
	scans := a.st.LatestScans()
	if len(scans) == 0 {
		fmt.Fprintln(errw, "No scan yet. Run: costmap scan")
		return exitFail
	}
	if *account != "" {
		found := false
		for _, s := range scans {
			found = found || (s != nil && s.AccountID == *account)
		}
		if !found {
			fmt.Fprintf(errw, "costmap: account %q has no scan yet. Run: costmap scan --account %s\n", *account, *account)
			return exitFail
		}
	}
	w := termWidth()
	render.Tree(out, a.tree(cur, *account), render.Options{Width: w, Color: useColor(w, *noColor, os.Getenv), Depth: *depth, ShowFree: *showFree})
	return exitOK
}

func (a *app) cmdFindings(args []string, out, errw io.Writer) int {
	fs := flag.NewFlagSet("findings", flag.ContinueOnError)
	fs.SetOutput(errw)
	currency := fs.String("currency", "", "EUR, USD or native (default: the saved setting, else the accounts' own currency when they share one, else EUR)")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		return unexpected(errw, "findings", fs.Arg(0))
	}
	cur, ok := currencyFlag(*currency)
	if !ok {
		return badCurrency(errw, "findings", *currency)
	}
	scans := a.st.LatestScans()
	if len(scans) == 0 {
		fmt.Fprintln(errw, "No scan yet. Run: costmap scan")
		return exitFail
	}
	// The same view and the same rate as "costmap tree", so that both commands show the same amounts and total.
	t, rates := a.build(cur, "")
	n, converted, unconverted := 0, false, false
	for _, s := range scans {
		if s == nil {
			continue
		}
		// The currency this account has in the tree: the display currency, or its own with --currency native.
		shown := t.AccountCurrency(s.AccountID)
		for _, r := range s.Resources {
			for _, f := range r.Findings {
				n++
				name := r.Name
				if name == "" {
					name = r.ShortID
				}
				if name == "" {
					name = r.ID
				}
				saving := ""
				if f.Saving > 0 {
					// Every saving is worded "up to", as on the page; one that is only an upper bound says so.
					tail := ""
					if f.SavingKind == model.SavingUpper {
						tail = "; an upper bound, not in the total"
					}
					native := strings.ToUpper(strings.TrimSpace(f.Currency))
					if native == "" {
						native = strings.ToUpper(strings.TrimSpace(s.Currency))
					}
					// Shown in the currency of its account in the tree when the pair can be converted, else left in
					// its own currency. Only a saving that was really converted carries "≈".
					text := amountText(f.Saving, native)
					if amt, ok := rates.Convert(f.Saving, native, shown); !ok {
						unconverted = true
					} else if native != shown {
						converted = true
						text = render.Money(view.Money{Micro: amt, Currency: shown, Converted: true})
					}
					saving = fmt.Sprintf(" (possible saving up to %s per month, list price%s)", text, tail)
				}
				fmt.Fprintf(out, "[%s] %s: %s %s%s\n    %s\n", clean(f.Badge), clean(s.AccountName), clean(name), clean(f.Title), saving, clean(f.Evidence))
			}
		}
	}
	// What the rules could and could not check in exactly these scans. A rule that lacked its data (metrics off or
	// denied, a resource too new for the window) is listed as not checked, never silently as "nothing found".
	checked, notChecked := findings.CheckedFor(scans)
	printChecked := func() {
		if len(checked) > 0 {
			fmt.Fprintln(out, "Checked:")
			for _, c := range checked {
				fmt.Fprintln(out, "  -", clean(c))
			}
		}
		if len(notChecked) > 0 {
			fmt.Fprintln(out, "Not checked:")
			for _, c := range notChecked {
				fmt.Fprintln(out, "  -", clean(c))
			}
		}
	}
	if n == 0 {
		fmt.Fprintln(out, "No findings.")
		printChecked()
		return exitOK
	}
	fmt.Fprintln(out)
	if sv := t.Totals.SavingParts(); len(sv) > 0 {
		// The sentence of the tree footer and of the page, word for word. One amount, or one per currency when the
		// accounts are shown in their own currencies: amounts in different currencies are never added up.
		fmt.Fprintf(out, "Possible saving: up to %s per month (%s).\n", render.MoneyList(sv), view.SavingTotalNote)
	} else {
		fmt.Fprintln(out, "No saving total: no finding has an exact or estimated saving that can be added up.")
	}
	if unconverted {
		target := t.Currency
		if target == "" {
			target = "the currency of their account"
		}
		fmt.Fprintf(out, "Savings in a currency that cannot be converted to %s are shown in their own currency and are not part of the total.\n", target)
	}
	if converted {
		line := fmt.Sprintf("≈ marks amounts converted at 1 EUR = %.4f USD, ECB reference rate", rates.USDPerEUR)
		if rates.Date != "" {
			line += " of " + rates.Date
		}
		if rates.Stale {
			line += " (may be out of date)"
		}
		fmt.Fprintln(out, line+".")
	}
	fmt.Fprintln(out, "Savings are estimates at public list prices, before discounts, credits and taxes.")
	fmt.Fprintln(out)
	printChecked()
	return exitOK
}

// cmdCompare prints the comparison of the AWS resources of the latest scans with their nearest equivalents on the
// EU-owned clouds (eucompare), as text, JSON (the answer of GET /api/compare) or CSV. The prices are the copy of
// the EU Cloud Price Index built into the binary: nothing is fetched but the exchange rate, as for every command.
func (a *app) cmdCompare(args []string, out, errw io.Writer) int {
	fs := flag.NewFlagSet("compare", flag.ContinueOnError)
	fs.SetOutput(errw)
	currency := fs.String("currency", "", "EUR, USD or native (default: the saved setting, else the currency of the AWS accounts when they share one, else EUR)")
	format := fs.String("format", "text", "text, json or csv")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		return unexpected(errw, "compare", fs.Arg(0))
	}
	cur, ok := currencyFlag(*currency)
	if !ok {
		return badCurrency(errw, "compare", *currency)
	}
	f := strings.ToLower(strings.TrimSpace(*format))
	if f != "text" && f != "json" && f != "csv" {
		fmt.Fprintf(errw, "costmap compare: --format must be text, json or csv, not %q\n", *format)
		return exitUsage
	}
	scans := a.st.LatestScans()
	if len(scans) == 0 {
		fmt.Fprintln(errw, "No scan yet. Run: costmap scan")
		return exitFail
	}
	opt := a.viewOptions(scans, cur, "")
	c := eucompare.Build(scans, eucompare.Options{Currency: opt.Currency, Rates: opt.Rates})
	var err error
	switch f {
	case "json":
		err = render.JSON(out, c)
	case "csv":
		err = render.CompareCSV(out, c)
	default:
		render.CompareText(out, c)
	}
	if err != nil {
		fmt.Fprintln(errw, "costmap:", err)
		return exitFail
	}
	return exitOK
}

func (a *app) cmdExport(format string, args []string, out, errw io.Writer) int {
	if len(args) > 0 {
		return unexpected(errw, format, args[0])
	}
	scans := a.st.LatestScans()
	if len(scans) == 0 {
		fmt.Fprintln(errw, "No scan yet. Run: costmap scan")
		return exitFail
	}
	var err error
	switch format {
	case "csv":
		err = render.CSV(out, view.Lines(scans))
	case "lines":
		err = render.JSON(out, view.BuildLines(scans))
	default:
		// The document of "Export JSON" on the page: the tree in the display currency in effect, and the scans.
		err = render.JSON(out, view.BuildDocument(scans, a.viewOptions(scans, "", "")))
	}
	if err != nil {
		fmt.Fprintln(errw, "costmap:", err)
		return exitFail
	}
	return exitOK
}

func (a *app) cmdAdvise(args []string, out, errw io.Writer) int {
	fs := flag.NewFlagSet("advise", flag.ContinueOnError)
	fs.SetOutput(errw)
	noRedact := fs.Bool("no-redact", false, "send real names and addresses (default: placeholders)")
	modelID := fs.String("model", "", "model id (default: the advisor's default)")
	yes := fs.Bool("yes", false, "do not ask before sending")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		return unexpected(errw, "advise", fs.Arg(0))
	}
	if a.ed.Name() == edition.Open {
		fmt.Fprintln(errw, "costmap:", edition.NotInOpen("The AI advisor is"))
		return exitLicence
	}
	if !a.plan().AI {
		fmt.Fprintln(errw, "costmap: the AI advisor is part of the paid plan. Install a licence key: costmap license install KEY")
		return exitLicence
	}
	scans := a.st.LatestScans()
	if len(scans) == 0 {
		fmt.Fprintln(errw, "No scan yet. Run: costmap scan")
		return exitFail
	}
	adv := a.ed.Advisor()
	if adv == nil {
		fmt.Fprintln(errw, "costmap: the advisor cannot run here")
		return exitFail
	}
	if backend, reason := adv.Available(); backend == "" {
		fmt.Fprintln(errw, "costmap: the advisor cannot run:", reason)
		return exitFail
	}
	opt := advice.Options{Model: *modelID, Redact: !*noRedact}
	ctx, cancel := signalContext()
	defer cancel()
	pre, err := adv.Preview(ctx, scans, opt)
	if err != nil {
		fmt.Fprintln(errw, "costmap:", err)
		return exitFail
	}
	// The size is estimated on this computer: counting it exactly would send the summary before the question below.
	fmt.Fprintf(errw, "This sends a summary of the scan to %s (model %s): about %d input tokens (estimated on this computer), estimated cost %s.\n", pre.Destination, pre.Model, pre.InputTokens, costText(pre.CostUSD))
	if !*yes {
		fmt.Fprintln(errw, "Nothing has been sent so far.")
	}
	if pre.Redacted {
		fmt.Fprintln(errw, "Names, addresses and account ids are replaced with placeholders.")
	} else {
		fmt.Fprintln(errw, "Real names and addresses are included (--no-redact).")
	}
	if !*yes {
		fmt.Fprint(errw, "Send it? Type yes: ")
		line, _ := bufio.NewReader(a.in).ReadString('\n')
		if strings.TrimSpace(strings.ToLower(line)) != "yes" {
			fmt.Fprintln(errw, "Nothing was sent.")
			return exitOK
		}
	}
	answer, err := adv.Run(ctx, scans, opt)
	if err != nil {
		fmt.Fprintln(errw, "costmap:", err) // the advisor's errors are sentences for the user
		return exitFail
	}
	fmt.Fprintln(out, answer.Summary)
	for i, it := range answer.Items {
		fmt.Fprintf(out, "\n%d. %s\n", i+1, it.Title)
		if len(it.Names) > 0 {
			fmt.Fprintln(out, "   Resources:", strings.Join(it.Names, ", "))
		}
		fmt.Fprintln(out, "   Evidence:", it.Evidence)
		if it.Saving > 0 {
			by := "computed by CostMap"
			if it.SavingKind == "upper" {
				by += "; an upper bound"
			}
			fmt.Fprintf(out, "   Possible saving: up to %s per month at list price (%s)\n", amountText(it.Saving, it.Currency), by)
		}
		for _, s := range it.Steps {
			fmt.Fprintln(out, "   -", s)
		}
		if it.Risk != "" {
			fmt.Fprintln(out, "   Risk:", it.Risk)
		}
	}
	if answer.Dropped > 0 {
		fmt.Fprintf(out, "\n%d suggestions were removed because they cited data that is not in the scan.\n", answer.Dropped)
	}
	return exitOK
}

func (a *app) cmdLicense(args []string, out, errw io.Writer) int {
	if len(args) == 0 {
		args = []string{"show"}
	}
	switch args[0] {
	case "show":
		p := a.plan()
		if a.ed.Name() == edition.Open {
			fmt.Fprintf(out, "Open edition. Plan: %s, %s, no AI advisor.\n", p.Name, edition.Accounts(p.MaxAccounts))
			fmt.Fprintln(out, "More accounts and the AI advisor: "+edition.ProSentence)
			return exitOK
		}
		fmt.Fprintf(out, "Plan: %s. Connected accounts allowed: %d. AI advisor: %v.\n", p.Name, p.MaxAccounts, p.AI)
		if p.Customer != "" {
			fmt.Fprintln(out, "Issued to:", p.Customer)
		}
		if p.Expires != nil {
			fmt.Fprintln(out, "Valid until:", p.Expires.Format("2006-01-02"))
		}
		if p.Problem != "" {
			fmt.Fprintln(out, "Stored key not accepted:", p.Problem)
		}
		return exitOK
	case "install":
		if len(args) != 2 {
			fmt.Fprintln(errw, "usage: costmap license install KEY")
			return exitUsage
		}
		p, err := a.ed.Install(context.Background(), args[1])
		if err != nil {
			fmt.Fprintln(errw, "costmap:", err)
			if edition.IsRefusal(err) {
				return exitLicence
			}
			return exitFail
		}
		fmt.Fprintf(out, "Licence installed. Plan: %s, accounts: %d, AI advisor: %v.\n", p.Name, p.MaxAccounts, p.AI)
		return exitOK
	case "remove":
		if err := a.ed.Remove(context.Background()); err != nil {
			fmt.Fprintln(errw, "costmap:", err)
			if edition.IsRefusal(err) {
				return exitLicence
			}
			return exitFail
		}
		fmt.Fprintln(out, "Licence removed. Plan: free.")
		return exitOK
	}
	fmt.Fprintln(errw, "usage: costmap license show|install KEY|remove")
	return exitUsage
}

// accountSet changes what can change after an account was added: the quota project of a Google Cloud account, and
// in CostMap Pro whether the billed amounts of an AWS account are read from Cost Explorer and the Cloud Billing
// export table of a Google Cloud account.
func (a *app) accountSet(args []string, cfg config.File, out, errw io.Writer) int {
	const use = "usage: costmap accounts set ID [--quota-project PROJECT_ID] [--cost-explorer on|off] [--billing-table TABLE]"
	if len(args) < 1 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(errw, use)
		return exitUsage
	}
	id := args[0]
	fs := flag.NewFlagSet("accounts set", flag.ContinueOnError)
	fs.SetOutput(errw)
	quota := fs.String("quota-project", "", "Google Cloud: the project requests with user credentials are counted against (empty: the default)")
	ce := fs.String("cost-explorer", "", "AWS, CostMap Pro: on or off. "+billed.CostExplorerSetting)
	table := fs.String("billing-table", "", "Google Cloud, CostMap Pro: "+billed.BillingTableSetting+" (empty: off)")
	if err := fs.Parse(args[1:]); err != nil {
		return exitUsage
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	*table = strings.TrimSpace(*table)
	ceValue := strings.ToLower(strings.TrimSpace(*ce))
	if len(set) == 0 || fs.NArg() > 0 || (*quota != "" && !gcpProjectRE.MatchString(*quota)) ||
		(set["cost-explorer"] && ceValue != "on" && ceValue != "off") || (*table != "" && !billed.ValidTable(*table)) {
		fmt.Fprintln(errw, use)
		return exitUsage
	}
	if (set["cost-explorer"] || set["billing-table"]) && a.ed.Billed() == nil {
		fmt.Fprintln(errw, "costmap:", edition.NotInOpen("Billed vs estimate is"))
		return exitLicence
	}
	for i := range cfg.Accounts {
		ac := &cfg.Accounts[i]
		if ac.ID != id {
			continue
		}
		if (set["quota-project"] || set["billing-table"]) && ac.Provider != "gcp" {
			fmt.Fprintf(errw, "costmap: %s is not a Google Cloud account\n", id)
			return exitFail
		}
		if set["cost-explorer"] && ac.Provider != "aws" {
			fmt.Fprintf(errw, "costmap: %s is not an AWS account\n", id)
			return exitFail
		}
		if set["quota-project"] {
			ac.GCPQuotaProject = *quota
		}
		if set["billing-table"] {
			ac.GCPBillingTable = *table
		}
		if set["cost-explorer"] {
			ac.CostExplorer = ceValue == "on"
		}
		if err := a.st.SaveConfig(cfg); err != nil {
			fmt.Fprintln(errw, "costmap:", err)
			return exitFail
		}
		switch {
		case set["quota-project"] && *quota == "":
			fmt.Fprintf(out, "%s: requests with user credentials are counted against the default quota project again.\n", id)
		case set["quota-project"]:
			fmt.Fprintf(out, "%s: requests with user credentials are counted against %s. The next scan reads the prices again.\n", id, *quota)
		}
		switch {
		case set["cost-explorer"] && ac.CostExplorer:
			fmt.Fprintf(out, "%s: each scan reads the billed amounts from Cost Explorer: two requests, about $0.02, billed by AWS. The profile needs ce:GetCostAndUsage (costmap policy billed).\n", id)
		case set["cost-explorer"]:
			fmt.Fprintf(out, "%s: Cost Explorer is not read.\n", id)
		}
		switch {
		case set["billing-table"] && ac.GCPBillingTable != "":
			fmt.Fprintf(out, "%s: each scan runs one read-only query of %s (a dry run first). It needs bigquery.jobs.create in the project the query runs in and bigquery.tables.getData on the table.\n", id, ac.GCPBillingTable)
		case set["billing-table"]:
			fmt.Fprintf(out, "%s: the billing export is not read.\n", id)
		}
		return exitOK
	}
	fmt.Fprintf(errw, "costmap: no account with id %q\n", id)
	return exitFail
}

// cmdBilled prints "Billed vs estimate" of the accounts (CostMap Pro): what each provider billed this month so far
// and last month, next to CostMap's estimate, by service, from the latest scans. The open edition says where to get it.
func (a *app) cmdBilled(args []string, out, errw io.Writer) int {
	fs := flag.NewFlagSet("billed", flag.ContinueOnError)
	fs.SetOutput(errw)
	only := fs.String("account", "", "only this account id")
	if err := fs.Parse(args); err != nil {
		return exitUsage
	}
	if fs.NArg() > 0 {
		return unexpected(errw, "billed", fs.Arg(0))
	}
	b := a.ed.Billed()
	if b == nil {
		fmt.Fprintln(errw, "costmap:", edition.NotInOpen("Billed vs estimate is"))
		return exitLicence
	}
	cfg := a.st.Config()
	if *only != "" && !hasAccount(cfg.Accounts, *only) {
		fmt.Fprintf(errw, "costmap: no account with id %q\n", *only)
		return exitFail
	}
	scans := a.st.LatestScans()
	opt := a.viewOptions(scans, "", "")
	tree := view.Build(scans, opt)
	shown := 0
	for _, acct := range cfg.Accounts {
		if *only != "" && acct.ID != *only {
			continue
		}
		var latest *model.Scan
		for _, sc := range scans {
			if sc != nil && sc.AccountID == acct.ID {
				latest = sc
			}
		}
		if shown > 0 {
			fmt.Fprintln(out)
		}
		render.BilledText(out, b.Compare(acct, latest, tree, opt))
		shown++
	}
	if shown == 0 {
		fmt.Fprintln(errw, "No account connected yet.")
		return exitFail
	}
	return exitOK
}
