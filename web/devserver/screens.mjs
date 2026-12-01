// Retakes the screenshots in web/devserver/screens. Run it from the repository root: "make screens", or
//
//   node web/devserver/screens.mjs [--out DIR] [--only NAME-PART] [--demo] [--pages]
//
// It builds the dev server, starts it once per scenario on a free loopback port, and drives a headless Chrome over
// the DevTools protocol. It needs Node 22 or newer (for the built-in WebSocket client), Go, and Chrome or Chromium
// (set CHROME to its path when it is not in a usual place). It has no dependencies and contacts no host but
// 127.0.0.1. With --demo it also takes the "demo-*" screenshots from "bin/costmap demo" (build it first), which is
// started with a proxy that leads nowhere, so that not even the exchange rate is fetched; with --pages the long
// pages are also written screen by screen (NAME.01.png, NAME.02.png, ...).
//
// While it takes the screenshots it also checks every page: the run fails when a page reports a script error, a
// Content-Security-Policy violation or a form control without an id or a name, when the page scrolls sideways,
// when an amount or a name is cut (by an ellipsis, or by a box that hides what does not fit), when two rows of a
// list, of the navigation or of a chart overlap, when the name, the bar and the amount of a chart row run into
// each other, when the centre of a donut runs into its ring or the parts of a row of its legend run into each
// other, when a line could break between "≈" and its amount, or when an amount reads "≈ <". Widths are
// compared as the browser lays them out, in fractions of a pixel.
import { spawn, execFileSync } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

const args = process.argv.slice(2);
const flag = (name) => { const i = args.indexOf(name); return i >= 0 ? args[i + 1] : ""; };
const outDir = flag("--out") || "web/devserver/screens";
const only = flag("--only");
const withDemo = args.includes("--demo");
const withPages = args.includes("--pages");

const DESKTOP = { width: 1440, height: 900, scale: 1 };
const LAPTOP = { width: 1024, height: 768, scale: 1 };
const PHONE = { width: 390, height: 844, scale: 2, mobile: true };
const SMALL = { width: 360, height: 800, scale: 2, mobile: true };

// The resources of the fixtures that the detail screenshots open: an instance with attached items, an idle
// instance with a finding, a snapshot with nothing but an upper bound, and a database with several cost lines.
const res = (id) => "#/r/" + encodeURIComponent(id);
const ATTACHED = res("arn:aws:ec2:eu-central-1:123456789012:instance/i-0a1b2c3d4e5f60001");
const IDLE = res("arn:aws:ec2:eu-central-1:123456789012:instance/i-0a1b2c3d4e5f60002");
const BOUND = res("arn:aws:ec2:eu-central-1:123456789012:snapshot/snap-0ddd00000000e901");
const RDS = res("arn:aws:rds:eu-central-1:123456789012:db:orders-db");
const ACCT = "#/a/aws-1a2b3c";
const KIND = ACCT + "/list?kind=aws.ec2.instance";
const DETAIL_READY = "#tab-panel .tab-body";

// The pages at the three sizes, in both colour schemes.
const pages = [
  ["home", "#/", ".summary"], ["account", ACCT, ".summary"], ["kind", KIND, ".table.list"], ["detail", ATTACHED, DETAIL_READY],
  ["finding", IDLE + "?tab=findings", ".fcard"], ["prices", ATTACHED + "?tab=prices", "#prices-table"], ["findings", "#/findings", ".table"], ["notpriced", ACCT + "/notpriced", ".table"], ["notscanned", ACCT + "/notscanned", ".table"],
  ["compare", "#/compare", "#eu-summary"], ["add-aws", "#/add/aws", "#aws-manual"], ["add-upcloud", "#/add/upcloud", "#up-token"], ["advisor", "#/advisor", ".page"], ["settings", "#/settings", "#lic-key"],
];
const shots = [];
for (const [name, route, ready] of pages) {
  for (const [size, view] of [["desktop", DESKTOP], ["laptop", LAPTOP], ["phone", PHONE]]) {
    for (const dark of [false, true]) shots.push({ name: `${name}-${size}${dark ? "-dark" : ""}`, route, ready, view, dark });
  }
}
shots.push(
  // The whole detail page; the written report in its dialog; the other tabs.
  { name: "detail-full-desktop", route: ATTACHED, ready: DETAIL_READY, full: true },
  { name: "detail-report-desktop", route: ATTACHED, ready: DETAIL_READY, steps: [["click", "#report-btn"], ["wait", "#report-body .rep"], ["waitText", "#report-title", "Report: "]] },
  { name: "detail-report-phone", route: ATTACHED, ready: DETAIL_READY, view: PHONE, steps: [["click", "#report-btn"], ["wait", "#report-body .rep"]] },
  { name: "detail-time-desktop", route: ATTACHED + "?tab=time", ready: "#tab-panel .line-chart" },
  { name: "detail-usage-desktop", route: IDLE + "?tab=usage", ready: "#tab-panel .meters" },
  { name: "detail-bound-desktop", route: BOUND, ready: DETAIL_READY, steps: [["waitText", "#tile-month", "upper bound"], ["absent", "#conclusion"], ["noText", "#tile-month", "not priced"], ["waitText", "#tab-panel", "Not in the estimate"], ["absent", "#tab-panel .donut-fig"]] },
  { name: "detail-rds-desktop", route: RDS, ready: DETAIL_READY, full: true },
  // Another display currency than that of the account: the hint and every amount in both.
  { name: "detail-eur-desktop", route: IDLE, ready: DETAIL_READY, steps: [["click", "#cur-eur"], ["waitText", "#tab-panel .about-pop", "Shown in EUR"]], after: [["click", "#cur-usd"], ["waitText", ".pill.est", "$"]] },
  { name: "detail-prices-eur-desktop", route: IDLE + "?tab=prices", ready: "#prices-table", steps: [["click", "#cur-eur"], ["waitText", "#prices-table", "€"]], after: [["click", "#cur-usd"], ["waitText", ".pill.est", "$"]] },
  // The donut of the categories with one row focused from the keyboard: its slice and its row are highlighted.
  { name: "home-donut-focus-desktop", route: "#/", ready: ".donut-fig", steps: [["sleep", 800], ["focus", ".donut-legend li:nth-child(2) .dl-row"], ["wait", ".donut.has-hi .slice-link.hi"], ["sleep", 250]], after: [["blur"]] },
  { name: "home-donut-focus-desktop-dark", route: "#/", ready: ".donut-fig", dark: true, steps: [["sleep", 800], ["focus", ".donut-legend li:nth-child(2) .dl-row"], ["wait", ".donut.has-hi .slice-link.hi"], ["sleep", 250]], after: [["blur"]] },
  // Accounts in different currencies: one number, their total in EUR marked "≈"; the amounts per currency under
  // "How this is calculated". The navigation never scrolls sideways, also in the narrowest window of the app.
  { name: "home-native-desktop", route: "#/", ready: ".summary", steps: [["click", "#cur-native"], ["waitText", ".summary .total", "≈"], ["waitText", ".pill.est", "€"], ["noText", ".pill.est", "+"],
    ["click", "#how-calc > summary"], ["waitText", "#how-calc", "+"], ["noScrollX", "#side"]], after: [["click", "#cur-usd"], ["waitText", ".summary .total", "$1,354"]] },
  { name: "account-native-760", route: ACCT, ready: ".summary", view: { width: 760, height: 900, scale: 1 }, steps: [["click", "#cur-native"], ["sleep", 400], ["noScrollX", "#side"]], after: [["click", "#cur-usd"], ["sleep", 300]] },
  { name: "home-native-760", route: "#/", ready: ".summary", view: { width: 761, height: 900, scale: 1 }, steps: [["click", "#cur-native"], ["waitText", ".summary .total", "≈"], ["noScrollX", "#side"]], after: [["click", "#cur-usd"], ["sleep", 300]] },
  // The resource page: one number with "Compare", the totals at the bottom of the Cost tab, no summary sentence.
  { name: "detail-header-desktop", route: ATTACHED, ready: DETAIL_READY, steps: [["wait", "#eu-from"], ["absent", "#compare-link"], ["absent", "#conclusion"], ["absent", "#tile-billed"], ["absent", "#tile-with"], ["absent", "#attached-items"], ["wait", "#tab-panel .cost-totals"]] },
  // The comparison: the section of the overview, its page, and the part of the Prices tab, with the call.
  { name: "home-eu-desktop", route: "#/", ready: "#eu-compare", steps: [["waitText", "#eu-coverage", "Compared "], ["wait", "#call-btn[href='https://moveinfra.eu/?ref=costmap#call']"], ["waitText", "#eu-compare .cta-offer", "Get CostMap Pro free for one month after the call."], ["scrollTo", "#eu-compare"]] },
  { name: "home-eu-phone-dark", route: "#/", ready: "#eu-compare", view: PHONE, dark: true, steps: [["scrollTo", "#eu-compare"]] },
  { name: "compare-eq-desktop", route: "#/compare", ready: "#eu-summary", steps: [["click", ".eq-btn"], ["wait", ".eq-row:not([hidden])"], ["sleep", 200], ["waitText", "#main", "Not compared"]] },
  { name: "prices-eu-desktop", route: ATTACHED + "?tab=prices", ready: "#prices-table", steps: [["wait", "#prices-table tr.eu"], ["waitText", "#prices-table", "EU-owned clouds"], ["waitText", "#eu-foot", "CC BY 4.0"], ["absent", "#eu-prices-table"], ["scrollTo", "#prices-table tbody.eu-group"]] },
  // An UpCloud server and storage device: the other EU clouds as a plain group of the Prices table, no green line, no call.
  ...[["desktop", DESKTOP], ["phone", PHONE]].flatMap(([size, view]) => [false, true].map((dark) => ({ name: `prices-upcloud-${size}${dark ? "-dark" : ""}`,
    route: res("00aa1111-2222-4333-8444-555566667777") + "?tab=prices", ready: "#prices-table", view, dark,
    steps: [["waitText", "#prices-table", "Other EU clouds"], ["waitText", "#prices-table", "Hetzner"], ["absent", "#prices-table tr.eu"], ["absent", "#eu-from"], ["absent", "#call-btn"], ["absent", "a[href*='ref=costmap']"]] }))),
  { name: "prices-upcloud-storage-desktop", route: res("01aa1111-2222-4333-8444-555566660002") + "?tab=prices", ready: "#prices-table", steps: [["waitText", "#prices-table", "Other EU clouds"], ["absent", "#eu-from"]] },
  // The green "from ... on EU clouds" of a header opens its panel with the four providers and the call; Esc closes it.
  { name: "detail-eu-from-desktop", route: ATTACHED, ready: "#eu-from", steps: [["click", "#eu-from > summary"], ["wait", "#eu-from[open] #eu-from-call[href='https://moveinfra.eu/?ref=costmap#call']"], ["waitText", "#eu-from .eu-pop", "Want the details and a fixed price for the move?"], ["waitText", "#eu-from .eu-pop .cta-offer", "CostMap Pro free for one month"]] },
  { name: "detail-eu-from-phone", route: ATTACHED, ready: "#eu-from", view: PHONE, steps: [["click", "#eu-from > summary"], ["wait", "#eu-from[open] .eu-mini"]] },
  { name: "account-eu-from-desktop", route: ACCT, ready: "#eu-from-acct", steps: [["waitText", "#eu-from-acct", "of the cost"], ["click", "#eu-from-acct > summary"], ["wait", "#eu-from-acct[open] #eu-from-acct-call"]] },
  { name: "home-eu-from-desktop", route: "#/", ready: "#eu-from-all", steps: [["waitText", "#eu-from-all", "of the cost"], ["click", "#eu-from-all > summary"], ["wait", "#eu-from-all[open] .eu-mini li.best"]] },
  // Billed vs estimate (CostMap Pro): the card of an account with its one line and, behind "Details", the services;
  // switched off; the token without billing access; the open edition. "Generate report" on the overview.
  ...[["desktop", DESKTOP], ["laptop", LAPTOP], ["phone", PHONE]].flatMap(([size, view]) => [false, true].map((dark) => ({ name: `account-billed-${size}${dark ? "-dark" : ""}`,
    route: ACCT, ready: "#billed-card .billed-headline", view, dark,
    steps: [["waitText", "#billed-headline", "Billed last month"], ["waitText", "#billed-headline", "CostMap estimate"], ["click", "#billed-details > summary"], ["waitText", "#billed-details", "not read by CostMap"], ["scrollTo", "#billed-card"]] }))),
  { name: "account-billed-upcloud-desktop", route: "#/a/upcloud-9f8e7d", ready: "#billed-card .billed-headline", steps: [["waitText", "#billed-headline", "%)"], ["click", "#billed-details > summary"], ["waitText", "#billed-details", "Managed Databases"], ["scrollTo", "#billed-card"]] },
  { name: "account-billed-native-desktop", route: ACCT, ready: "#billed-card .billed-headline", steps: [["click", "#cur-eur"], ["waitText", "#billed-headline", "€"], ["click", "#billed-details > summary"], ["waitText", "#billed-details", "converted"], ["scrollTo", "#billed-card"]], after: [["click", "#cur-usd"], ["sleep", 300]] },
  { name: "account-billed-off-desktop", scenario: "billedoff", route: ACCT, ready: "#billed-card #billed-msg", steps: [["waitText", "#billed-msg", "Cost Explorer"], ["wait", "#billed-settings[href='#/settings']"], ["scrollTo", "#billed-card"]] },
  { name: "account-billed-fail-desktop", scenario: "billedfail", route: "#/a/upcloud-9f8e7d", ready: "#billed-card #billed-msg", steps: [["waitText", "#billed-msg", "billing access"], ["wait", "#billed-link"], ["scrollTo", "#billed-card"]] },
  { name: "account-billed-open-desktop", scenario: "open", route: ACCT, ready: "#billed-pro", steps: [["absent", "#billed-headline"], ["scrollTo", "#billed-card"]] },
  { name: "account-billed-open-phone-dark", scenario: "open", route: ACCT, ready: "#billed-pro", view: PHONE, dark: true, steps: [["scrollTo", "#billed-card"]] },
  ...[["desktop", DESKTOP], ["phone", PHONE]].flatMap(([size, view]) => [false, true].map((dark) => ({ name: `home-report-${size}${dark ? "-dark" : ""}`,
    route: "#/", ready: "#report-all", view, dark, steps: [["wait", "#report-all[download][href^='/api/report?currency=']"]] }))),
  { name: "home-report-open-desktop", scenario: "open", route: "#/", ready: "#report-pro", steps: [["absent", "#report-all"], ["wait", "#report-pro-link"]] },
  { name: "home-report-open-phone-dark", scenario: "open", route: "#/", ready: "#report-pro", view: PHONE, dark: true },
  { name: "settings-billed-desktop", scenario: "billedoff,gcp", route: "#/settings", ready: "#billed-settings", steps: [["wait", "#ce-aws-1a2b3c"], ["wait", "#bq-table-gcp-5e6f7a"], ["scrollTo", "#billed-settings"]] },
  { name: "settings-billed-phone-dark", scenario: "gcp", route: "#/settings", ready: "#billed-settings", view: PHONE, dark: true, steps: [["scrollTo", "#billed-settings"]] },
  { name: "settings-billed-open-desktop", scenario: "open", route: "#/settings", ready: "#billed-settings-pro", steps: [["scrollTo", "#billed-settings"]] },
  { name: "kind-search-desktop", route: KIND + "&q=prod", ready: ".table.list" },
  { name: "home-360", route: "#/", ready: ".summary", view: SMALL },
  { name: "kind-360", route: KIND, ready: ".table.list", view: SMALL },
  { name: "drawer-phone", route: ACCT, ready: ".summary", view: PHONE, steps: [["click", "#menu-btn"], ["sleep", 300]] },
  { name: "add-desktop", route: "#/add", ready: "#add-aws", steps: [["wait", "a#add-gcp[href='#/add/gcp']"], ["absent", "#soon-google-cloud"], ["wait", "#soon-microsoft-azure[aria-disabled=true]"], ["absent", ".choice.soon[href]"], ["absent", "a.choice.soon"]] },
  { name: "add-phone", route: "#/add", ready: "#add-aws", view: PHONE, full: true },
  { name: "add-phone-dark", route: "#/add", ready: "#add-aws", view: PHONE, dark: true, full: true },
  { name: "add-desktop-dark", route: "#/add", ready: "#add-aws", dark: true },
  { name: "home-5000-desktop", scenario: "big", route: ACCT + "/list?kind=aws.ec2.instance", ready: ".table.list" },
  { name: "home-empty-desktop", scenario: "empty", route: "#/", ready: ".empty" },
  { name: "add-empty-desktop", scenario: "empty", route: "#/add", ready: "#add-aws" },
  { name: "home-error-desktop", scenario: "error", route: "#/", ready: ".notice.err", errorsExpected: true },
  { name: "home-loading-desktop", scenario: "slow", route: "#/", ready: ".skel", errorsExpected: true },
  { name: "detail-onescan-desktop", scenario: "onescan", route: ATTACHED + "?tab=time", ready: DETAIL_READY, steps: [["waitText", "#tab-panel", "One scan so far. The chart fills in as you scan again."]] },
  { name: "account-failed-desktop", scenario: "scanfail", route: "#/a/upcloud-9f8e7d", ready: ".acct-badge.h-failed", steps: [["waitText", ".notice.err", "The last scan of this account failed"]] },
  { name: "findings-empty-desktop", scenario: "nofindings", route: "#/findings", ready: ".empty" },
  // The steps of the AWS account are discovered while the scan runs: an indeterminate bar and "N steps done".
  { name: "scan-running-desktop", scenario: "scanning", route: "#/scan", ready: ".scan-acct .progress.indeterminate", steps: [["wait", ".scan-acct .steps li:nth-child(3)", 30000]] },
  { name: "scan-running-phone", scenario: "scanning", route: "#/scan", ready: ".scan-acct .progress.indeterminate", view: PHONE },
  { name: "scan-rail-desktop", scenario: "scanning", route: ACCT, ready: ".acct-badge.h-scanning" },
  { name: "scan-finished-desktop", route: "#/scan", ready: "#scan-start", steps: [["click", "#scan-start"], ["wait", ".notice.warn, .notice.ok", 30000]] },
  { name: "add-demo-desktop", scenario: "demo", route: "#/add/aws", ready: "#demo-note", steps: [["absent", "#aws-add"], ["absent", "#up-add"], ["absent", "#policy-text"]] },
  { name: "advisor-consent-desktop", scenario: "pro", route: "#/advisor", ready: "#adv-send" },
  { name: "advisor-answer-desktop", scenario: "pro", route: "#/advisor", ready: "#adv-send", steps: [["click", "#adv-send"], ["wait", ".item"]] },
  { name: "advisor-answer-phone", scenario: "pro", route: "#/advisor", ready: "#adv-send", view: PHONE, steps: [["click", "#adv-send"], ["wait", ".item"]] },
  { name: "settings-pro-desktop", scenario: "pro", route: "#/settings", ready: "#lic-key" },
  { name: "advisor-open-desktop", scenario: "open", route: "#/advisor", ready: "#adv-pro" },
  { name: "detail-ai-open-desktop", scenario: "open", route: IDLE + "?tab=ai", ready: "#ai-pro" },
  { name: "settings-open-desktop", scenario: "open", route: "#/settings", ready: "#edition", steps: [["absent", "#lic-key"]] },
  { name: "add-open-desktop", scenario: "open", route: "#/add/aws", ready: "#limit-note" },
  // Creating the read-only access of an AWS account: the base profile, the stack while it is polled (the link that
  // opens the AWS console is never clicked here: no host but 127.0.0.1 is contacted), the lines of the profile,
  // the account added; an MFA profile; a stack that rolls back. The manual way stays, folded.
  ...[["desktop", DESKTOP], ["phone", PHONE]].flatMap(([size, view]) => [false, true].map((dark) => ({ name: `add-aws-setup-${size}${dark ? "-dark" : ""}`, scenario: "empty,app", route: "#/add/aws", ready: "#setup-base", view, dark,
    steps: [["select", "#setup-base", "default"], ["click", "#setup-start"], ["waitText", "#aws-setup", "Signed in as"], ["wait", "#setup-open"], ["absent", "#setup-lines"]] }))),
  { name: "add-aws-polling-desktop", scenario: "empty,app", route: "#/add/aws", ready: "#setup-base", steps: [["select", "#setup-base", "default"], ["click", "#setup-start"], ["wait", "#setup-poll"], ["click", "#setup-poll"], ["waitText", "#setup-status", "Creating the stack"], ["wait", "#setup-status .events li"]] },
  ...[["desktop", DESKTOP], ["phone", PHONE]].flatMap(([size, view]) => [false, true].map((dark) => ({ name: `add-aws-lines-${size}${dark ? "-dark" : ""}`, scenario: "empty,app", route: "#/add/aws", ready: "#setup-base", view, dark,
    steps: [["select", "#setup-base", "default"], ["click", "#setup-start"], ["wait", "#setup-poll"], ["click", "#setup-poll"], ["wait", "#setup-lines", 30000], ["waitText", "#setup-lines", "source_profile = default"], ["scrollTo", "#setup-write"]] }))),
  { name: "add-aws-added-desktop", scenario: "empty,app", route: "#/add/aws", ready: "#setup-base", steps: [["select", "#setup-base", "default"], ["click", "#setup-start"], ["wait", "#setup-poll"], ["click", "#setup-poll"], ["wait", "#setup-write", 30000], ["click", "#setup-write"], ["wait", ".scan-acct", 30000]] },
  { name: "add-aws-mfa-desktop", scenario: "empty,mfa,app", route: "#/add/aws", ready: "#setup-base", steps: [["select", "#setup-base", "staging"], ["click", "#setup-start"], ["waitText", "#setup-stop", "MFA code"], ["absent", "#setup-open"]] },
  { name: "add-aws-stackfail-desktop", scenario: "empty,stackfail,app", route: "#/add/aws", ready: "#setup-base", steps: [["select", "#setup-base", "default"], ["click", "#setup-start"], ["wait", "#setup-poll"], ["click", "#setup-poll"], ["waitText", "#setup-status", "ROLLBACK_COMPLETE", 30000], ["waitText", "#setup-status", "Invalid principal"], ["absent", "#setup-write"]] },
  { name: "add-aws-profile-by-hand-desktop", scenario: "empty,app", route: "#/add/aws", ready: "#aws-mode-manual", full: true, steps: [["click", "#aws-mode-auto"], ["click", "#aws-profile-by-hand > summary"], ["wait", "#policy-text"]] },
  // The manual way: the only one in a browser; in the Mac app the default while no AWS profile exists.
  ...[["desktop", DESKTOP], ["phone", PHONE]].flatMap(([size, view]) => [false, true].map((dark) => ({ name: `add-aws-manual-${size}${dark ? "-dark" : ""}`, scenario: "empty", route: "#/add/aws", ready: "#aws-manual", view, dark, full: true,
    steps: [["absent", "#aws-mode-auto"], ["absent", "#setup-base"], ["wait", "#aws-open-iam[href='https://console.aws.amazon.com/iam/home#/users/create']"], ["wait", "#aws-auto-note"]] }))),
  { name: "add-aws-manual-check-desktop", scenario: "empty", route: "#/add/aws", ready: "#aws-key-id", steps: [["type", "#aws-key-id", "AKIAIOSFODNN7EXAMPLE"], ["type", "#aws-secret", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"], ["click", "#aws-key-check"], ["waitText", "#aws-manual", "Access works"], ["wait", "#aws-key-add:not([disabled])"], ["click", "#aws-key-add"], ["wait", ".scan-acct", 30000]] },
  { name: "add-aws-manual-temporary-desktop", scenario: "empty", route: "#/add/aws", ready: "#aws-key-id", errorsExpected: true, steps: [["type", "#aws-key-id", "ASIAIOSFODNN7EXAMPLE"], ["type", "#aws-secret", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"], ["click", "#aws-key-check"], ["waitText", "#aws-manual", "temporary key"]] },
  { name: "add-aws-modes-app-desktop", scenario: "empty,app", route: "#/add/aws", ready: "#aws-mode-manual", steps: [["wait", "#aws-mode-auto[aria-selected=true]"], ["wait", "#setup-base"], ["click", "#aws-mode-manual"], ["wait", "#aws-mode-manual[aria-selected=true]"], ["wait", "#aws-key-id"], ["absent", "#aws-auto-note"]] },
  ...[["desktop", DESKTOP], ["phone", PHONE]].map(([size, view]) => ({ name: `add-gcp-manual-${size}`, scenario: "empty", route: "#/add/gcp", ready: "#gcp-manual", view, full: true,
    steps: [["absent", "#gcp-signin"], ["wait", "#gcpm-file"], ["type", "#gcpm-project", "example-project-123456"], ["wait", "#gcpm-open[href='https://console.cloud.google.com/iam-admin/serviceaccounts?project=example-project-123456']"]] })),
  // Google Cloud: the command to sign in with its copy button, the project, Check access with the identity it
  // found (and a project it may not read), the role folded with its link.
  ...[["desktop", DESKTOP], ["phone", PHONE]].flatMap(([size, view]) => [false, true].map((dark) => ({ name: `add-gcp-${size}${dark ? "-dark" : ""}`, scenario: "empty,app", route: "#/add/gcp", ready: "#gcp-mode-auto", view, dark,
    steps: [["click", "#gcp-mode-auto"], ["click", "#gcp-other-ways > summary"], ["click", "#gcp-advanced > summary"], ["waitText", "#gcp-cmd", "gcloud auth application-default login"], ["wait", "#gcp-copy"], ["wait", "#gcp-key"], ["wait", "#gcp-quota"], ["wait", "#gcp-perms"]] }))),
  { name: "add-gcp-pick-desktop", scenario: "empty,app", route: "#/add/gcp", ready: "#gcp-mode-auto", steps: [["click", "#gcp-mode-auto"], ["wait", "#gcp-project-pick"], ["select", "#gcp-project-pick", "example-project-123456"], ["waitText", "#gcp-identity", "jane@example.com"], ["wait", "#gcp-add:not([disabled])"], ["wait", "#help-call[href='https://moveinfra.eu/?ref=costmap#call']"]] },
  { name: "add-aws-guide-desktop", scenario: "empty", route: "#/add/aws", ready: "#add-guide", steps: [["waitText", "#add-guide", "Create a read-only user"], ["wait", "#add-guide .info-link[href='https://docs.aws.amazon.com/IAM/latest/UserGuide/id_users_create.html']"], ["wait", "#help-box #help-call"], ["click", "#aws-policy-fold > summary"], ["wait", "#policy-text"]] },
  { name: "add-aws-guide-phone", scenario: "empty", route: "#/add/aws", ready: "#add-guide", view: PHONE, full: true, steps: [["wait", "#add-help-link"]] },
  { name: "add-gcp-browser-nopick-desktop", scenario: "empty", route: "#/add/gcp", ready: "#gcp-manual", steps: [["absent", "#gcp-mode-auto"], ["absent", "#gcp-project-pick"], ["wait", "#help-email"]] },
  { name: "add-gcp-check-desktop", scenario: "empty,app", route: "#/add/gcp", ready: "#gcp-mode-auto", steps: [["click", "#gcp-mode-auto"], ["type", "#gcp-project", "example-project-123456"], ["click", "#gcp-check"], ["waitText", "#gcp-identity", "jane@example.com"], ["waitText", "#gcp-identity", "Example Shop"], ["wait", "#gcp-add:not([disabled])"]] },
  { name: "add-gcp-error-desktop", scenario: "empty,app", route: "#/add/gcp", ready: "#gcp-mode-auto", errorsExpected: true, steps: [["click", "#gcp-mode-auto"], ["type", "#gcp-project", "broken-project"], ["click", "#gcp-check"], ["waitText", "#gcp-identity", "resourcemanager.projects.get"]] },
  { name: "add-gcp-perms-desktop", scenario: "empty,app", route: "#/add/gcp", ready: "#gcp-mode-auto", full: true, steps: [["click", "#gcp-mode-auto"], ["click", "#gcp-perms > summary"], ["wait", "#gcp-perms-text"], ["waitText", "#gcp-perms", "roles/cloudsql.viewer"], ["wait", "#gcp-perms-link[href='https://github.com/moveinfra/costmap/blob/main/docs/gcp-permissions.json']"]] },
  // Google Cloud: "Sign in with Google" runs gcloud (faked by the dev server for 3 seconds), then checks the access
  // again; without gcloud the install link. The quota project of a connected project in Settings.
  { name: "add-gcp-signin-desktop", scenario: "empty,app", route: "#/add/gcp", ready: "#gcp-mode-auto", steps: [["click", "#gcp-mode-auto"], ["type", "#gcp-project", "example-project-123456"], ["click", "#gcp-signin"], ["waitText", "#gcp-signin-status", "A browser window opened"], ["waitText", "#gcp-identity", "jane@example.com", 15000]] },
  { name: "add-gcp-nogcloud-desktop", scenario: "empty,nogcloud,app", route: "#/add/gcp", ready: "#gcp-mode-auto", steps: [["click", "#gcp-mode-auto"], ["click", "#gcp-signin"], ["wait", "#gcp-install[href='https://cloud.google.com/sdk/docs/install']"], ["wait", "#gcp-cmd"]] },
  { name: "settings-gcp-desktop", scenario: "gcp", route: "#/settings", ready: "#gcp-settings", steps: [["type", "#gcp-quota-gcp-5e6f7a", "example-quota-654321"], ["click", "#gcp-quota-save-gcp-5e6f7a"], ["waitText", "#gcp-settings", "Saved. The next scan reads the prices again"]] },
  { name: "add-upcloud-empty-phone", scenario: "empty", route: "#/add/upcloud", ready: "#up-open", view: PHONE, steps: [["waitText", "#up-advice", "allowed IP range"]] },
  // The AI review of one resource: the button, what would be sent, the answer.
  { name: "detail-ai-consent-desktop", scenario: "pro", route: IDLE + "?tab=ai", ready: "#ai-ask", steps: [["click", "#ai-ask"], ["wait", "#ai-send"]] },
  { name: "detail-ai-answer-desktop", scenario: "pro", route: IDLE + "?tab=ai", ready: "#ai-ask", steps: [["click", "#ai-ask"], ["wait", "#ai-send"], ["click", "#ai-send"], ["wait", "#ai-review .item"]] },
);

// What "bin/costmap demo" shows: every page at the three sizes, light and dark, and the long pages from top to
// bottom. In the demo no real account can be connected: "Add an account" has the one line and neither flow.
const demoRes = (id) => "#/r/" + encodeURIComponent(id);
const DEMO_API = demoRes("arn:aws:ec2:eu-central-1:123456789012:instance/i-003a51aa4e42368ae");
const DEMO_VOLUME = demoRes("arn:aws:ec2:eu-central-1:123456789012:volume/vol-09155021e30196827");
const DEMO_LOGS = demoRes("arn:aws:logs:eu-central-1:123456789012:log-group:/aws/lambda/order-events");
const DEMO_ENDPOINT = demoRes("arn:aws:ec2:eu-central-1:123456789012:vpc-endpoint/vpce-0a48c77e4e3633a9f");
const DEMO_SERVER = demoRes("00130994-1a6d-4679-8a3f-d087d95580e4");
const DEMO_GCP_WEB = demoRes("//compute.googleapis.com/projects/example-project-123456/zones/europe-west1-b/instances/web-1");
const DEMO_JENKINS = demoRes("arn:aws:ec2:eu-central-1:123456789012:instance/i-0f4a2d3d9b84b4699");
const demoPages = [
  ["home", "#/", ".summary .total"], ["account", "#/a/demo-aws", ".summary .total"], ["upcloud", "#/a/demo-upcloud", ".summary .total"],
  ["kind", "#/a/demo-aws/list?kind=aws.ec2.instance", ".table.list"], ["volumes", "#/list?kind=aws.ebs.volume", ".table.list"],
  ["detail", DEMO_API, DETAIL_READY], ["prices", DEMO_API + "?tab=prices", "#prices-table"], ["compare", "#/compare", "#eu-summary"], ["upcloud-prices", DEMO_SERVER + "?tab=prices", "#prices-table"], ["finding", DEMO_JENKINS + "?tab=findings", ".fcard"], ["findings", "#/findings", ".table"],
  ["notpriced", "#/notpriced", ".table"], ["notscanned", "#/a/demo-aws/notscanned", ".table"], ["unseen", "#/a/demo-upcloud/unseen", ".table"],
  ["add", "#/add", "#demo-note"], ["scan", "#/scan", "#scan-start"], ["advisor", "#/advisor", ".page"], ["settings", "#/settings", "#lic-key"],
];
const demoShots = [];
for (const [name, route, ready] of demoPages) {
  for (const [size, view] of [["desktop", DESKTOP], ["laptop", LAPTOP], ["phone", PHONE]]) {
    for (const dark of [false, true]) demoShots.push({ name: `demo-${name}-${size}${dark ? "-dark" : ""}`, route, ready, view, dark, sweep: size !== "laptop" && !dark });
  }
}
demoShots.push(
  { name: "demo-add-aws-desktop", route: "#/add/aws", ready: "#demo-note", steps: [["absent", "#aws-add"], ["absent", "#up-token"], ["absent", "#policy-text"],
    ["waitText", "#demo-note", "The demo cannot connect real accounts. Run costmap without demo to connect one."]] },
  { name: "demo-add-gcp-desktop", route: "#/add/gcp", ready: "#demo-note", steps: [["absent", "#gcp-project"], ["absent", "#gcp-add"]] },
  // The made-up Google Cloud project: its account page and an instance with its finding and the EU clouds.
  { name: "demo-account-gcp-desktop", route: "#/a/demo-gcp", ready: ".summary .total", steps: [["waitText", ".side-title", "example-project-123456"]] },
  { name: "demo-detail-gcp-desktop", route: DEMO_GCP_WEB, ready: DETAIL_READY, steps: [["waitText", "#main", "n2-standard-4"], ["wait", "#eu-from"]] },
  // The detail opened from a link, with nothing clicked before: a volume names the instance it is attached to,
  // a log group with nothing but an upper bound shows "up to", not "not priced", units follow their quantity.
  { name: "demo-detail-attached-to-desktop", route: DEMO_VOLUME, ready: DETAIL_READY, steps: [["waitText", "#attached-to", "api-1"], ["noText", "#attached-to", "arn:aws"]] },
  { name: "demo-detail-upper-bound-desktop", route: DEMO_LOGS, ready: DETAIL_READY, steps: [["waitText", "#tile-month", "up to"], ["waitText", "#tile-month", "upper bound"], ["absent", "#conclusion"]] },
  { name: "demo-detail-units-desktop", route: DEMO_ENDPOINT, ready: DETAIL_READY, steps: [["click", "#report-btn"], ["waitText", "#report-estimate", "2 Availability Zones"], ["waitText", "#report-estimate", "per Availability Zone"]] },
  { name: "demo-detail-formula-desktop", route: DEMO_SERVER, ready: DETAIL_READY, steps: [["click", "#report-btn"], ["waitText", "#report-estimate", "1 server x €0.012053/h x 672 h"], ["noText", "#report-estimate", "EUR/h"]] },
  { name: "demo-detail-history-desktop", route: DEMO_SERVER + "?tab=time", ready: DETAIL_READY, steps: [["waitText", "#tab-panel", "Demo data: the earlier scans are made up"]] },
  { name: "demo-home-usd-desktop", route: "#/", ready: ".summary .total", sweep: true, steps: [["click", "#cur-usd"], ["waitText", ".summary .total", "$"], ["sleep", 300]], after: [["click", "#cur-eur"], ["sleep", 300]] },
  // The Cost tab of a resource with one part: no ring, the amount alone. An account in its own currency: a donut.
  { name: "demo-detail-onepart-desktop", route: demoRes("arn:aws:ec2:eu-central-1:123456789012:volume/vol-08f69160ea78a563b"), ready: DETAIL_READY, steps: [["wait", ".donut.single"], ["absent", ".donut-fig"], ["waitText", ".donut-legend", "100%"]] },
  { name: "demo-account-native-desktop", route: "#/a/demo-aws", ready: ".summary .total", sweep: true, steps: [["click", "#cur-native"], ["waitText", ".donut-centre", "$"], ["sleep", 300]], after: [["click", "#cur-eur"], ["sleep", 300]] },
  { name: "demo-account-native-phone-dark", route: "#/a/demo-aws", ready: ".summary .total", view: PHONE, dark: true, steps: [["click", "#cur-native"], ["waitText", ".donut-centre", "$"], ["scrollTo", ".donut"], ["sleep", 300]], after: [["click", "#cur-eur"], ["sleep", 300]] },
  { name: "demo-home-native-desktop", route: "#/", ready: ".summary .total", sweep: true, steps: [["click", "#cur-native"], ["waitText", ".summary .total", "≈"], ["noScrollX", "#side"], ["waitText", "#main", "no charts of all accounts together"], ["absent", ".donut"], ["sleep", 300]], after: [["click", "#cur-eur"], ["sleep", 300]] },
  { name: "demo-kind-native-phone", route: "#/list?kind=aws.ebs.volume", ready: ".table.list", view: PHONE, sweep: true, steps: [["click", "#cur-native"], ["sleep", 500]], after: [["click", "#cur-eur"], ["sleep", 300]] },
  { name: "demo-notscanned-text-desktop", route: "#/a/demo-aws/notscanned", ready: ".table", steps: [["waitText", ".table", "The credentials may not call rds:DescribeDBInstances."], ["noText", ".table", "Access denied"]] },
  { name: "demo-drawer-phone", route: "#/a/demo-upcloud", ready: ".summary", view: PHONE, steps: [["click", "#menu-btn"], ["sleep", 300]] },
  { name: "demo-scan-running-desktop", route: "#/scan", ready: "#scan-start", steps: [["click", "#scan-start"], ["wait", ".scan-acct .steps li"], ["sleep", 400]], after: [["wait", "#scan-start", 60000]] },
);

function chromePath() {
  const found = [process.env.CHROME, "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", "/Applications/Chromium.app/Contents/MacOS/Chromium",
    "/usr/bin/google-chrome", "/usr/bin/chromium", "/usr/bin/chromium-browser"].find((p) => p && existsSync(p));
  if (!found) throw new Error("Chrome was not found; set CHROME to the path of Chrome or Chromium");
  return found;
}

const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

// firstLine resolves with the first line a process prints that matches the pattern.
function firstLine(stream, pattern, what) {
  return new Promise((resolve, reject) => {
    let buf = "";
    const timer = setTimeout(() => reject(new Error("timed out waiting for " + what)), 30000);
    stream.on("data", (d) => {
      buf += d;
      const m = pattern.exec(buf);
      if (m) { clearTimeout(timer); resolve(m); }
    });
  });
}

// A DevTools protocol connection to one page.
class Page {
  constructor(ws) { this.ws = ws; this.id = 0; this.pending = new Map(); this.problems = []; }
  static async open(base, targetId) {
    const info = targetId ? { id: targetId } : await (await fetch(base + "/json/new?about:blank", { method: "PUT" })).json();
    const ws = new WebSocket(base.replace("http", "ws") + "/devtools/page/" + info.id);
    await new Promise((res, rej) => { ws.onopen = res; ws.onerror = () => rej(new Error("cannot connect to Chrome")); });
    const p = new Page(ws);
    ws.onmessage = (e) => p.onMessage(JSON.parse(e.data));
    for (const d of ["Page", "Runtime", "Log", "Audits"]) await p.send(d + ".enable");
    return p;
  }
  onMessage(m) {
    if (m.id && this.pending.has(m.id)) {
      const { resolve, reject } = this.pending.get(m.id);
      this.pending.delete(m.id);
      return m.error ? reject(new Error(m.error.message)) : resolve(m.result);
    }
    if (m.method === "Runtime.exceptionThrown") this.problems.push("script error: " + (m.params.exceptionDetails.exception?.description || m.params.exceptionDetails.text));
    if (m.method === "Log.entryAdded" && m.params.entry.level === "error") this.problems.push("console: " + m.params.entry.text + " " + (m.params.entry.url || ""));
    if (m.method === "Audits.issueAdded") {
      const d = m.params.issue.details || {};
      const kind = d.genericIssueDetails?.errorType || m.params.issue.code;
      if (/^Form/.test(kind) || m.params.issue.code === "ContentSecurityPolicyIssue") this.problems.push("issue: " + kind + " " + JSON.stringify(d.contentSecurityPolicyIssueDetails?.violatedDirective || ""));
    }
  }
  send(method, params = {}) {
    const id = ++this.id;
    return new Promise((resolve, reject) => {
      this.pending.set(id, { resolve, reject });
      this.ws.send(JSON.stringify({ id, method, params }));
    });
  }
  async eval(expression) {
    const r = await this.send("Runtime.evaluate", { expression, returnByValue: true, awaitPromise: true });
    if (r.exceptionDetails) throw new Error("evaluate failed: " + (r.exceptionDetails.exception?.description || r.exceptionDetails.text));
    return r.result.value;
  }
  async wait(selector, timeout = 15000) {
    const end = Date.now() + timeout;
    while (Date.now() < end) {
      if (await this.eval(`!!document.querySelector(${JSON.stringify(selector)})`)) return;
      await sleep(50);
    }
    throw new Error("timed out waiting for " + selector + (this.problems.length ? " (page problems: " + this.problems.join("; ") + ")" : ""));
  }
  async waitText(selector, text, timeout = 15000) {
    const end = Date.now() + timeout;
    while (Date.now() < end) {
      if (await this.eval(`(document.querySelector(${JSON.stringify(selector)})?.textContent || "").includes(${JSON.stringify(text)})`)) return;
      await sleep(50);
    }
    throw new Error(`timed out waiting for ${JSON.stringify(text)} in ${selector}`);
  }
  async step([what, a, b, c]) {
    const q = JSON.stringify(a);
    switch (what) {
      case "click": await this.wait(a); return this.eval(`document.querySelector(${q}).click()`);
      case "clickText": await this.wait(a); return this.eval(`[...document.querySelectorAll(${q})].find((e) => e.textContent.includes(${JSON.stringify(b)})).click()`);
      case "wait": return this.wait(a, b);
      case "select": await this.wait(a); return this.eval(`(() => { const e = document.querySelector(${q}); e.value = ${JSON.stringify(b)}; e.dispatchEvent(new Event("change")); })()`);
      // "type" fills a text field as typing would: the value, then an input event.
      case "type": await this.wait(a); return this.eval(`(() => { const e = document.querySelector(${q}); e.value = ${JSON.stringify(b)}; e.dispatchEvent(new Event("input")); })()`);
      case "waitText": return this.waitText(a, b, c);
      case "sleep": return sleep(a);
      // The box scrolls neither sideways itself nor holds anything wider than it (the navigation column).
      case "noScrollX": { const bad = await this.eval(`(() => { const e = document.querySelector(${q}); if (!e) return "missing"; if (e.scrollWidth > e.clientWidth + 0.5) return "scrolls sideways by " + (e.scrollWidth - e.clientWidth) + "px"; const r = e.getBoundingClientRect(); const out = [...e.querySelectorAll("*")].find((x) => { const b = x.getBoundingClientRect(); return b.width > 0 && (b.right > r.right + 0.5 || b.left < r.left - 0.5); }); return out ? (out.className || out.tagName) + " is wider than the box" : ""; })()`); if (bad) throw new Error(a + ": " + bad); return; }
      case "absent": if (await this.eval(`!!document.querySelector(${q})`)) throw new Error(a + " is on the page and must not be"); return;
      case "noText": if (await this.eval(`(document.querySelector(${q})?.textContent || "").includes(${JSON.stringify(b)})`)) throw new Error(`${a} shows ${JSON.stringify(b)} and must not`); return;
      // A headless page has no focused window, so that focus events are not sent: "focus" emulates a focused
      // window until "blur" ends it.
      case "focus": await this.wait(a); await this.send("Emulation.setFocusEmulationEnabled", { enabled: true }); return this.eval(`document.querySelector(${q}).focus()`);
      case "blur": await this.eval(`document.activeElement && document.activeElement.blur()`); return this.send("Emulation.setFocusEmulationEnabled", { enabled: false });
      case "scrollTo": await this.wait(a); return this.eval(`window.scrollTo(0, document.querySelector(${q}).getBoundingClientRect().top + window.scrollY - 8)`);
    }
    throw new Error("unknown step " + what);
  }
  // checks returns what is wrong with the page as it is shown now. Widths and places are those of the browser's
  // own layout, in fractions of a pixel (getBoundingClientRect of the boxes and of the text inside them): the
  // rounded scrollWidth and clientWidth miss a text that is cut by less than a pixel.
  async checks() {
    return this.eval(`(() => {
      const out = [];
      const doc = document.documentElement;
      if (doc.scrollWidth > doc.clientWidth + 1) out.push("the page scrolls sideways: " + doc.scrollWidth + " > " + doc.clientWidth);
      for (const el of document.querySelectorAll("input, select, textarea")) if (!el.id && !el.name) out.push("form control without id or name: " + el.outerHTML.slice(0, 80));
      const EPS = 0.5;
      const px = (v) => Math.round(v * 100) / 100;
      const seen = (el) => el.checkVisibility ? el.checkVisibility({ checkVisibilityCSS: true }) : el.offsetParent !== null;
      // The box of the text that is shown: text for screen readers only (.sr-only) is not on the screen.
      const textBox = (el) => {
        const r = document.createRange();
        const walk = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
        let box = null;
        for (let n = walk.nextNode(); n; n = walk.nextNode()) {
          if (n.parentElement && n.parentElement.closest(".sr-only") || !n.textContent.trim()) continue;
          r.selectNodeContents(n);
          const b = r.getBoundingClientRect();
          if (!b.width && !b.height) continue;
          box = box ? { left: Math.min(box.left, b.left), top: Math.min(box.top, b.top), right: Math.max(box.right, b.right), bottom: Math.max(box.bottom, b.bottom) } : { left: b.left, top: b.top, right: b.right, bottom: b.bottom };
        }
        if (!box) { r.selectNodeContents(el); return r.getBoundingClientRect(); }
        box.width = box.right - box.left; box.height = box.bottom - box.top;
        return box;
      };
      // clippedBy says by how much a text is hidden by a box around it that cuts what does not fit (overflow
      // hidden or clip). A box that scrolls does not cut: what does not fit is reached by scrolling it.
      const clippedBy = (el) => {
        const t = textBox(el);
        if (!t.width || !t.height) return 0;
        for (let a = el; a && a !== document.body; a = a.parentElement) {
          const cs = getComputedStyle(a);
          if (a.closest(".sr-only")) return 0;
          if (cs.textOverflow === "ellipsis") return 999;
          // Each direction on its own: the navigation cuts sideways (nothing may be wider than it) and scrolls
          // down, so a text below its fold is not cut.
          const cutX = /hidden|clip/.test(cs.overflowX), cutY = /hidden|clip/.test(cs.overflowY);
          if (cutX || cutY) {
            const b = a.getBoundingClientRect();
            const d = Math.max(cutX ? Math.max(t.right - b.right, b.left - t.left) : 0, cutY ? Math.max(t.bottom - b.bottom, b.top - t.top) : 0);
            if (d > EPS) return d;
          }
        }
        return 0;
      };
      const label = (el) => JSON.stringify((el.textContent || "").trim().slice(0, 60));
      // Amounts and names are never cut, and neither are the counts of the navigation.
      for (const el of document.querySelectorAll(".num, .amt, .more, .nav-amt, .nav-count, .nm, .pill, .badge, .crumbs li, .tick, .endlabel")) {
        if (!seen(el)) continue;
        const d = clippedBy(el);
        if (d > 0) out.push((el.matches(".nm, .crumbs li") ? "a name" : "an amount") + " is cut by " + px(d) + " px: " + label(el) + " (" + (el.getAttribute("class") || "") + ")");
      }
      for (const el of document.querySelectorAll("*")) {
        // A file input's file name is cut by the browser itself; that is not a name of ours.
        if (getComputedStyle(el).textOverflow === "ellipsis" && seen(el) && !el.matches("input[type=file]")) out.push("text-overflow: ellipsis on " + el.tagName + "." + el.className);
      }
      // Rows of a list do not overlap: each starts at or after the end of the one before it.
      for (const list of document.querySelectorAll(".nav-list, .rail-list, .bars, .meters, .refs, .steps-list, .chips, tbody, .kv, .donut-legend")) {
        if (!seen(list)) continue;
        const kids = [...list.children].filter(seen);
        for (let i = 1; i < kids.length; i++) {
          const a = kids[i - 1].getBoundingClientRect(), b = kids[i].getBoundingClientRect();
          if (b.top < a.bottom - EPS && b.left < a.right - EPS && a.left < b.right - EPS) out.push("two rows overlap in " + list.className + ": " + label(kids[i - 1]) + " and " + label(kids[i]));
        }
      }
      // The cells of a table row stay apart, also where a narrow page turns the row into a card.
      for (const tr of document.querySelectorAll("tr")) {
        if (!seen(tr)) continue;
        const cells = [...tr.children].filter(seen).map((c) => [c, textBox(c)]).filter(([, r]) => r.width > 0);
        for (let i = 0; i < cells.length; i++) for (let j = i + 1; j < cells.length; j++) {
          const [, a] = cells[i], [, b] = cells[j];
          if (a.right > b.left + EPS && b.right > a.left + EPS && a.bottom > b.top + EPS && b.bottom > a.top + EPS) out.push("two cells of a row run into each other: " + label(cells[i][0]) + " and " + label(cells[j][0]));
        }
      }
      // In a chart row and a navigation item, the name, the bar and the amount stay apart.
      for (const row of document.querySelectorAll(".bar-row, .meter, .nav-item")) {
        if (!seen(row)) continue;
        const parts = [...row.querySelectorAll(":scope > .bar-name, :scope > .bar-track, :scope > .bar-amt, :scope > .nm, :scope > .amt, :scope > .nav-label, :scope > .nav-count")].filter(seen).map((p) => [p, p.getBoundingClientRect()]);
        for (let i = 0; i < parts.length; i++) for (let j = i + 1; j < parts.length; j++) {
          const [, a] = parts[i], [, b] = parts[j];
          if (a.right > b.left + EPS && b.right > a.left + EPS && a.bottom > b.top + EPS && b.bottom > a.top + EPS) out.push("parts of a row run into each other: " + label(row));
        }
        const box = row.getBoundingClientRect();
        for (const [p, r] of parts) if (r.right > box.right + EPS || r.left < box.left - EPS) out.push("a part leaves its row: " + label(p));
      }
      // A donut: its centre stays inside the hole of the ring, the ring and its legend do not overlap, and in a
      // row of the legend the swatch, the name, the amount and the share stay apart and inside the row. A donut
      // has at least two slices; one part is shown as its amount alone.
      for (const d of document.querySelectorAll(".donut")) {
        if (!seen(d)) continue;
        const fig = d.querySelector(".donut-fig"), legend = d.querySelector(".donut-legend");
        if (fig) {
          const svgEl = fig.querySelector("svg"), f = svgEl.getBoundingClientRect();
          const scale = f.width / svgEl.viewBox.baseVal.width;
          const hole = 66 * scale, cx = f.left + f.width / 2, cy = f.top + f.height / 2;
          for (const t of fig.querySelectorAll(".donut-centre > *")) {
            const b = textBox(t);
            for (const [x, y] of [[b.left, b.top], [b.right, b.top], [b.left, b.bottom], [b.right, b.bottom]]) {
              if (Math.hypot(x - cx, y - cy) > hole - 2) { out.push("the centre of a donut runs into its ring: " + label(t)); break; }
            }
          }
          if (fig.querySelectorAll(".slice").length < 2) out.push("a donut with fewer than two slices");
          const l = legend.getBoundingClientRect();
          if (l.left < f.right - EPS && l.top < f.bottom - EPS && f.top < l.bottom - EPS && f.left < l.right - EPS) out.push("a donut runs into its legend");
        }
        for (const row of d.querySelectorAll(".dl-row")) {
          const box = row.getBoundingClientRect();
          const parts = [...row.querySelectorAll(":scope > .swatch, :scope > .dl-name, :scope > .dl-amt, :scope > .dl-share")].filter(seen).map((p) => [p, textBox(p).width ? textBox(p) : p.getBoundingClientRect()]);
          for (let i = 0; i < parts.length; i++) for (let j = i + 1; j < parts.length; j++) {
            const [, a] = parts[i], [, b] = parts[j];
            if (a.right > b.left + EPS && b.right > a.left + EPS && a.bottom > b.top + EPS && b.bottom > a.top + EPS) out.push("parts of a legend row run into each other: " + label(row));
          }
          for (const [p, r] of parts) if (r.right > box.right + EPS || r.left < box.left - EPS) out.push("a part leaves its legend row: " + label(p));
        }
      }
      // "≈" is joined to its amount by a no-break space everywhere, and never stands before "<0.01".
      const loose = /≈ [^ ]{0,12}/.exec(document.body.innerText);
      if (loose) out.push("a line could break after the approximate sign: " + JSON.stringify(loose[0]));
      const both = /≈[ \\u00a0]*<[^ ]{0,10}/.exec(document.body.innerText);
      if (both) out.push("an amount below one cent carries the approximate sign: " + JSON.stringify(both[0]));
      return out;
    })()`);
  }
  // sweep walks the page from where it is to its end, a screen at a time, and returns what checks finds on the
  // way; with a file name it writes one picture per screen.
  async sweep(file) {
    const found = [];
    for (let i = 1; i < 400; i++) {
      await sleep(120);
      found.push(...(await this.checks()));
      if (file) await this.shot(file.replace(/\.png$/, "." + String(i).padStart(2, "0") + ".png"));
      const more = await this.eval(`(() => { const y = window.scrollY; window.scrollBy(0, Math.round(window.innerHeight * 0.85)); return window.scrollY > y; })()`);
      if (!more) return found;
    }
    throw new Error("the page does not end");
  }
  async shot(file, clipToViewport = true) {
    const r = await this.send("Page.captureScreenshot", { format: "png", captureBeyondViewport: !clipToViewport });
    writeFileSync(file, Buffer.from(r.data, "base64"));
  }
}

async function take(page, base, list, failures) {
  for (const s of list) {
    if (only && !s.name.includes(only)) continue;
    const view = s.view || DESKTOP;
    await page.send("Emulation.setDeviceMetricsOverride", { width: view.width, height: view.height, deviceScaleFactor: view.scale, mobile: !!view.mobile });
    // The same picture on every computer: the colour scheme of the shot, and motion as most people have it.
    await page.send("Emulation.setEmulatedMedia", { features: [{ name: "prefers-color-scheme", value: s.dark ? "dark" : "light" }, { name: "prefers-reduced-motion", value: "no-preference" }] });
    page.problems = [];
    await page.send("Page.navigate", { url: "about:blank" });
    await page.send("Page.navigate", { url: base + "/" + s.route });
    await page.wait(s.ready || "#main .page");
    for (const st of s.steps || []) await page.step(st);
    await sleep(350); // fonts, the first frame of a transition, the answer of a request that was just started
    const found = [...(s.errorsExpected ? [] : page.problems), ...(await page.checks())];
    await page.shot(join(outDir, s.name + ".png"), !s.full);
    if (s.sweep) found.push(...(await page.sweep(withPages ? join(outDir, s.name + ".png") : "")), ...page.problems);
    for (const st of s.after || []) await page.step(st);
    console.log((found.length ? "FAIL " : "ok   ") + s.name);
    for (const f of [...new Set(found)]) { console.log("       " + f); failures.push(s.name + ": " + f); }
  }
}

async function main() {
  mkdirSync(outDir, { recursive: true });
  const tmp = mkdtempSync(join(tmpdir(), "costmap-screens-"));
  const children = [];
  const failures = [];
  try {
    const chrome = spawn(chromePath(), ["--headless=new", "--remote-debugging-port=0", "--user-data-dir=" + join(tmp, "chrome"), "--no-first-run",
      "--no-default-browser-check", "--hide-scrollbars", "--disable-gpu", "--force-color-profile=srgb", "about:blank"], { stdio: ["ignore", "ignore", "pipe"] });
    children.push(chrome);
    const m = await firstLine(chrome.stderr, /DevTools listening on ws:\/\/([^/\s]+)\//, "Chrome");
    const devtools = "http://" + m[1];
    const page = await Page.open(devtools);

    const scenarios = [...new Set(shots.filter((s) => !only || s.name.includes(only)).map((s) => s.scenario || "default"))];
    if (scenarios.length) {
      const bin = join(tmp, "devserver");
      execFileSync("go", ["build", "-o", bin, "./web/devserver"], { stdio: "inherit" });
      for (const scenario of scenarios) {
        const srv = spawn(bin, ["-web", "web", "-fixtures", "web/devserver/fixtures", "-scenario", scenario], { stdio: ["ignore", "pipe", "inherit"] });
        children.push(srv);
        const url = (await firstLine(srv.stdout, /(http:\/\/127\.0\.0\.1:\d+)\//, "the dev server"))[1];
        await take(page, url, shots.filter((s) => (s.scenario || "default") === scenario), failures);
        srv.kill();
      }
    }
    if (withDemo) {
      if (!existsSync("bin/costmap")) throw new Error("bin/costmap is missing; run make build first");
      // The proxy leads nowhere: the demo contacts no host, not even the ECB for the exchange rate (it then uses
      // the rate built into the binary and marks it as stale).
      const env = { ...process.env, HTTPS_PROXY: "http://127.0.0.1:9", HTTP_PROXY: "http://127.0.0.1:9", NO_PROXY: "" };
      const demo = spawn("bin/costmap", ["demo", "--no-open", "--port", "0"], { stdio: ["ignore", "pipe", "inherit"], env });
      children.push(demo);
      const link = (await firstLine(demo.stdout, /(http:\/\/127\.0\.0\.1:\d+\/auth\?code=\S+)/, "costmap demo"))[1];
      await page.send("Page.navigate", { url: link }); // signs this browser in; the page continues to / by itself
      await page.wait("#main .page");
      await take(page, link.slice(0, link.indexOf("/auth")), demoShots, failures);
      demo.kill("SIGINT");
    }
  } finally {
    for (const c of children) c.kill();
    await sleep(200);
    rmSync(tmp, { recursive: true, force: true });
  }
  if (failures.length) {
    console.error("\n" + failures.length + " problems:\n  " + failures.join("\n  "));
    process.exit(1);
  }
}

main().catch((err) => { console.error(err.stack || String(err)); process.exit(1); });
