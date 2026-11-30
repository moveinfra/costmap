// Table tests for the pure helpers of app.js. Run by web_test.go when node is installed: node pure_test.js <app.js> <view fixture>
"use strict";
const assert = require("node:assert/strict");
const path = require("node:path");
const p = require(path.resolve(process.argv[2]));
const tree = require(path.resolve(process.argv[3]));

const micro = [
  [0, "USD", "$0.00"], [1, "USD", "<$0.01"], [4999, "USD", "<$0.01"], [5000, "USD", "$0.01"], [14999, "EUR", "€0.01"],
  [15000, "EUR", "€0.02"], [1005000, "USD", "$1.01"], [999995000, "USD", "$1,000.00"], [1260410000, "USD", "$1,260.41"],
  [1234567890000, "EUR", "€1,234,567.89"], [-12345678, "EUR", "-€12.35"], [-1, "USD", "-<$0.01"], [-5000, "USD", "-$0.01"],
  [2500000, "CHF", "2.50\u00a0CHF"], [3000, "CHF", "<0.01\u00a0CHF"], [1500000, "", "1.50"], [NaN, "USD", "—"], [undefined, "USD", "—"],
];
for (const [m, c, want] of micro) assert.equal(p.fmtMicro(m, c), want, `fmtMicro(${m}, ${c})`);

const money = [
  [null, undefined, "—"], [null, { ref: true }, "(—)"], [{ micro: 9520000, currency: "USD" }, { ref: true }, "($9.52)"],
  [{ micro: 9520000, currency: "EUR", converted: true }, undefined, "≈\u00a0€9.52"], [{ micro: 100, currency: "USD", converted: true }, { ref: true }, "(<$0.01)"],
  [{ micro: 0, currency: "EUR" }, undefined, "€0.00"],
  // Below one cent the amount reads "<€0.01" and carries no "≈": "less than a cent" holds at any rate.
  [{ micro: 4999, currency: "EUR", converted: true }, undefined, "<€0.01"], [{ micro: 5000, currency: "EUR", converted: true }, undefined, "≈\u00a0€0.01"],
  [{ micro: -100, currency: "EUR", converted: true }, undefined, "-<€0.01"], [{ micro: 100, currency: "CHF", converted: true }, undefined, "<0.01\u00a0CHF"],
  [{ micro: 0, currency: "EUR", converted: true }, undefined, "€0.00"],
];
for (const [m, o, want] of money) assert.equal(p.fmtMoney(m, o), want, `fmtMoney(${JSON.stringify(m)})`);
assert.equal(p.approx({ micro: 100, currency: "EUR", converted: true }), false);
assert.equal(p.approx({ micro: 5000, currency: "EUR", converted: true }), true);
assert.equal(p.approx({ micro: 5000, currency: "EUR" }), false);
assert.equal(p.approx({ micro: 0, currency: "EUR", converted: true }), false);
assert.equal(p.approx(null), false);
assert.equal(p.refAmount(null, { micro: 100, currency: "EUR", converted: true }), "(up to <€0.01)");
assert.equal(p.fmtMoneyList([{ micro: 100, currency: "EUR", converted: true }, { micro: 2000000, currency: "USD", converted: true }], "up to "), "up to <€0.01 + up to ≈\u00a0$2.00");

const numbers = [[13000, 2, "13,000"], [13000.5, 2, "13,000.5"], [0.031, 4, "0.031"], [1234.5678, 1, "1,234.6"], [-0.001, 2, "0"], [-2.5, 2, "-2.5"]];
for (const [v, d, want] of numbers) assert.equal(p.fmtNumber(v, d), want, `fmtNumber(${v})`);

const prices = [[0.0456, "USD", "$0.0456"], [0.0000133334, "USD", "$0.0000133334"], [1, "EUR", "€1.00"], [0.1 + 0.2, "USD", "$0.30"], [1200.5, "EUR", "€1,200.50"], [0, "USD", "$0.00"]];
for (const [v, c, want] of prices) assert.equal(p.fmtUnitPrice(v, c), want, `fmtUnitPrice(${v})`);

assert.equal(p.basisWord("list"), "list price");
assert.equal(p.basisWord("usage"), "measured");
assert.equal(p.basisWord("none"), "not priced");
assert.equal(p.plural(1, "finding", "findings"), "1 finding");
assert.equal(p.plural(5000, "row", "rows"), "5,000 rows");

const now = Date.parse("2026-11-29T22:00:00Z");
const ago = [["2026-11-29T21:59:40Z", "just now"], ["2026-11-29T21:46:00Z", "14 min ago"], ["2026-11-29T19:00:00Z", "3 h ago"], ["2026-11-20T22:00:00Z", "9 days ago"], ["0001-01-01T00:00:00Z", ""], ["", ""], [null, ""], ["nonsense", ""]];
for (const [iso, want] of ago) assert.equal(p.fmtAgo(iso, now), want, `fmtAgo(${iso})`);
assert.equal(p.periodName("2026-11", now), "November");
assert.equal(p.periodName("2025-12", now), "December 2025");
assert.equal(p.periodName("soon", now), "soon");
assert.deepEqual(p.splitScope("eu-central-1 / rds snapshots"), { region: "eu-central-1", service: "rds snapshots" });
assert.deepEqual(p.splitScope("billing summary"), { region: "billing summary", service: "" });

// Row amounts.
const parts = [
  [{ kind: "ref" }, { monthly: { micro: 9520000, currency: "USD" } }, { pre: "", main: "($9.52)", extras: [] }],
  [{ kind: "account", at_least: true }, { monthly: { micro: 1260410000, currency: "USD" }, notPriced: 1 }, { pre: "at least", main: "$1,260.41", extras: ["+ 1 not priced"] }],
  // Nothing but an upper bound: it is the amount of the row, without a dash in front, as in the terminal.
  [{ kind: "kind" }, { monthly: null, upTo: { micro: 27000000, currency: "USD" }, notPriced: 0 }, { pre: "", main: "up to $27.00", extras: [] }],
  [{ kind: "resource" }, { monthly: null, upTo: { micro: 2320000, currency: "EUR", converted: true }, notPriced: 0 }, { pre: "", main: "up to ≈\u00a0€2.32", extras: [] }],
  [{ kind: "account", at_least: true }, { monthly: null, upTo: { micro: 27000000, currency: "USD" }, notPriced: 0 }, { pre: "", main: "up to $27.00", extras: [] }],
  // With something that is not priced the dash stays: it stands for that, and the bound is added to it.
  [{ kind: "resource" }, { monthly: null, upTo: { micro: 27000000, currency: "USD" }, notPriced: 1 }, { pre: "", main: "—", extras: ["up to $27.00"] }],
  [{ kind: "kind" }, { monthly: null, upTo: { micro: 27000000, currency: "USD" }, notPriced: 2 }, { pre: "", main: "—", extras: ["+ 2 not priced", "+ up to $27.00"] }],
  [{ kind: "notpriced" }, { monthly: null, upTo: { micro: 27000000, currency: "USD" }, notPriced: 3 }, { pre: "", main: "—", extras: ["up to $27.00"] }],
  [{ kind: "resource" }, { monthly: { micro: 5000000, currency: "USD" }, upTo: { micro: 27000000, currency: "USD" }, notPriced: 0 }, { pre: "", main: "$5.00", extras: ["+ up to $27.00"] }],
  [{ kind: "category" }, { monthly: { micro: 1000000, currency: "EUR", converted: true }, upTo: { micro: 2000000, currency: "EUR", converted: true }, notPriced: 2 }, { pre: "", main: "≈\u00a0€1.00", extras: ["+ 2 not priced", "+ up to ≈\u00a0€2.00"] }],
  [{ kind: "resource" }, { monthly: null, notPriced: 1 }, { pre: "", main: "—", extras: [] }],
  [{ kind: "resource" }, { monthly: { micro: 5000000, currency: "USD" }, notPriced: 1 }, { pre: "", main: "$5.00", extras: ["+ part not priced"] }],
  [{ kind: "notpriced" }, { monthly: null, notPriced: 3 }, { pre: "", main: "—", extras: [] }],
  [{ kind: "notscanned" }, { monthly: null }, { pre: "", main: "", extras: [] }],
  [{ kind: "line" }, { monthly: null, upTo: { micro: 1170000000, currency: "USD" } }, { pre: "", main: "up to $1,170.00", extras: [] }],
];
for (const [n, m, want] of parts) assert.deepEqual(p.amountParts(n, m), want, `amountParts(${JSON.stringify(n)})`);

// Requests: every write carries Content-Type application/json, also without a body (the server answers 415 otherwise).
for (const m of ["POST", "PUT", "DELETE"]) {
  const o = p.requestOptions(m, undefined);
  assert.equal(o.headers["Content-Type"], "application/json", m + " without a body");
  assert.equal("body" in o, false, m + " without a body sends none");
  assert.equal(o.credentials, "same-origin");
}
assert.deepEqual(p.requestOptions("POST", { a: 1 }), { method: "POST", headers: { Accept: "application/json", "Content-Type": "application/json" }, credentials: "same-origin", cache: "no-store", body: '{"a":1}' });
for (const m of ["GET", "HEAD"]) assert.equal("Content-Type" in p.requestOptions(m, undefined).headers, false, m + " has no content type");

// Scan screen.
const acct = (status, message, extra) => Object.assign({ regions: {}, order: [], status, message: message || "", resources: 0, gaps: 0 }, extra || {});
const withStep = (status) => ({ regions: { r: { order: ["ec2"], steps: { ec2: { status } } } }, order: ["r"] });
const run = (...list) => ({ order: list.map((_, i) => "a" + i), accounts: Object.fromEntries(list.map((a, i) => ["a" + i, a])) });
assert.deepEqual(p.scanOutcome(run(acct("done", "", { resources: 3 }))), { kind: "ok", text: "Scan finished." });
assert.equal(p.scanOutcome(run(acct("done", "", { gaps: 1 }))).kind, "gaps");
assert.equal(p.scanOutcome(run(acct("done", "", { gaps: 1 }))).text, "Scan finished with gaps. What could not be read is not in the totals.");
assert.equal(p.scanOutcome(run(acct("failed", "Scan failed: timeout"))).kind, "gaps");
assert.equal(p.scanOutcome(run(acct("done", "", withStep("denied")))).kind, "gaps");
const cancelledText = "Scan cancelled. Accounts that had not finished keep their previous scan.";
assert.deepEqual(p.scanOutcome(run(acct("failed", "Scan cancelled."))), { kind: "cancelled", text: cancelledText });
assert.deepEqual(p.scanOutcome(run(acct("cancelled", ""))), { kind: "cancelled", text: cancelledText });
assert.equal(p.scanOutcome(run(acct("done", "", { gaps: 2 }), acct("failed", "Scan cancelled."))).kind, "cancelled");
assert.ok(!/gaps|finished\./.test(cancelledText));
assert.equal(p.isCancelled(acct("failed", "Scan failed: x")), false);
assert.equal(p.isCancelled(acct("done", "Scan cancelled.")), false);
assert.equal(p.accountState(acct("failed", "Scan cancelled.")), "cancelled");
assert.equal(p.accountState(acct("failed", "Scan failed: x")), "failed");
assert.equal(p.accountState(acct("done", "", { resources: 83, gaps: 1 })), "done: 83 resources, 1 gap");
assert.equal(p.accountState(acct("", "")), "queued");
assert.equal(p.accountState(acct("", "", withStep("scanning"))), "scanning");
// Step counts are not resources: the line never says "resources", and no count once the account event is there.
// While a scan runs the steps seen so far are not the steps there will be: without a total stated by the provider
// the line counts what is done and names no total ("16 of 17" would read "nearly finished" when 40 steps follow).
assert.equal(p.scanStepsLine(3, 17, 12, ""), "3 steps done · 12 items read so far");
assert.equal(p.scanStepsLine(16, 17, 49, "", false, 0), "16 steps done · 49 items read so far");
assert.equal(p.scanStepsLine(1, 1, 1, ""), "1 step done · 1 item read so far");
assert.ok(!/ of /.test(p.scanStepsLine(16, 17, 49, "")), "no share of a total that is still growing");
// The provider stated its total up front: a share of it.
assert.equal(p.scanStepsLine(3, 5, 12, "", false, 17), "3 of 17 steps · 12 items read so far");
assert.equal(p.scanStepsLine(0, 1, 0, "", false, 1), "0 of 1 step · 0 items read so far");
// Once the account's scan is over the count is final.
assert.equal(p.scanStepsLine(16, 17, 49, "done"), "16 steps done");
assert.equal(p.scanStepsLine(17, 17, 49, "done", false, 17), "17 steps done");
assert.equal(p.scanStepsLine(4, 17, 9, "failed"), "4 steps done");
assert.equal(p.scanStepsLine(0, 0, 0, ""), "Waiting to start.");
assert.equal(p.scanStepsLine(13, 13, 20, "failed", true), "13 steps finished before the scan was cancelled");
assert.equal(p.scanStepsLine(0, 0, 0, "failed", true), "0 steps finished before the scan was cancelled");
// The bar: indeterminate until the scan ends, unless the total is known up front.
assert.deepEqual(p.scanBar(16, "", false, 0, 17), { mode: "unknown" });
assert.deepEqual(p.scanBar(0, "", false, 0, 1), { mode: "unknown" });
assert.deepEqual(p.scanBar(0, "", false, 0, 0), { mode: "waiting" }, "queued: no step yet, an empty bar");
assert.deepEqual(p.scanBar(0, "", false, 17, 0), { mode: "known", now: 0, max: 17 });
assert.deepEqual(p.scanBar(3, "", false, 17), { mode: "known", now: 3, max: 17 });
assert.deepEqual(p.scanBar(20, "", false, 17), { mode: "known", now: 17, max: 17 }, "never more than the total");
assert.deepEqual(p.scanBar(16, "done", false, 0), { mode: "done" });
assert.deepEqual(p.scanBar(16, "done", false, 17), { mode: "done" });
assert.deepEqual(p.scanBar(4, "failed", false, 17), { mode: "none" });
assert.deepEqual(p.scanBar(4, "cancelled", false, 0), { mode: "none" });
assert.deepEqual(p.scanBar(4, "failed", true, 0), { mode: "none" });
assert.equal(p.regionLine("eu-central-1", 3, 4, false), "eu-central-1: 3 services done");
assert.equal(p.regionLine("eu-central-1", 1, 4, false), "eu-central-1: 1 service done");
assert.equal(p.regionLine("eu-central-1", 3, 7, true), "eu-central-1: 3 of 7 services");
assert.equal(p.regionLine("account", 1, 1, true), "account: 1 of 1 service");
// A region's count is final only when every step of the account is known: the scan is over, or the provider said
// how many steps there are and as many were reported. "13 of 14 services" must not count against a growing total.
assert.equal(p.stepsFinal("", 0, 12), false, "steps are still being discovered");
assert.equal(p.stepsFinal("", 37, 14), false, "the total is known, but 23 steps are still to come: a region may get more services");
assert.equal(p.stepsFinal("", 37, 37), true);
assert.equal(p.stepsFinal("done", 0, 12), true);
assert.equal(p.stepsFinal("failed", 37, 14), true);
assert.equal(p.regionLine("eu-central-1", 13, 14, p.stepsFinal("", 37, 14)), "eu-central-1: 13 services done");

// Accounts screen.
const scanned = { id: "x", name: "prod", provider: "aws", aws_profile: "prod", cloud_id: "123456789012", last_scan: "2026-11-29T21:46:00Z", resources: 83, gaps: 1 };
assert.deepEqual(p.accountFacts(scanned, now), ["AWS 123456789012", "profile prod", "scanned 14 min ago: 83 resources, 1 gap"]);
assert.deepEqual(p.accountFacts(Object.assign({}, scanned, { locked: true }), now).slice(-1), ["over the plan limit: not scanned"]);
assert.deepEqual(p.accountFacts({ provider: "upcloud", locked: true }, now), ["UpCloud", "not scanned yet", "over the plan limit: not scanned"]);
assert.deepEqual(p.accountFacts({ provider: "demo", scanning: true, locked: false }, now), ["Demo", "scanning"]);
assert.equal(p.secretPlace("keyring"), "the keychain of this computer");
assert.equal(p.secretPlace("file"), "a secrets file in the CostMap data folder (readable only by you)");
assert.equal(p.secretPlace(""), "the secret store of this computer");
assert.equal(p.secretPlace(undefined), "the secret store of this computer");
assert.equal(p.secretPlace("vault"), "the secret store of this computer");

// Utilisation: network has its own window, and the raw key net_days is not a row.
const ec2 = p.usageView({ days: 14, cpu_avg: 8.7, cpu_max: 41.2, cpu_p99: 30, net_out_gb: 22.6, net_in_gb: 310.2, extra: { net_days: 30 } });
assert.deepEqual(ec2.windows, ["Measured over 14 days.", "Network in and out: measured over 30 days."]);
assert.ok(!ec2.pairs.some((x) => /net days/.test(x[0])));
assert.deepEqual(ec2.pairs.filter((x) => /Network/.test(x[0])), [["Network out", "22.6 GB"], ["Network in", "310.2 GB"]]);
assert.deepEqual(p.usageView({ days: 0, net_out_gb: 1, net_in_gb: 2, extra: { net_days: 30 } }).windows, ["Network in and out: measured over 30 days."]);
assert.deepEqual(p.usageView({ days: 0, net_out_gb: 1 }).windows, [], "no window known: no sentence, never 0 days");
assert.deepEqual(p.usageView({ days: 14, cpu_avg: 1, net_out_gb: 1, extra: { net_days: 14 } }).windows, ["Measured over 14 days."]);
assert.deepEqual(p.usageView({ days: 14, cpu_avg: 1, net_out_gb: 1 }).windows, ["Measured over 14 days."]);
assert.deepEqual(p.usageView({ days: 1, cpu_max: 3 }).windows, ["Measured over 1 day."]);
const ebs = p.usageView({ days: 30, extra: { ops: 12 } });
assert.deepEqual(ebs.windows, ["Measured over 30 days."]);
assert.deepEqual(ebs.pairs.slice(-1), [["ops", "12"]]);
assert.deepEqual(p.usageView({ days: 0 }).windows, []);

assert.ok(/works once/.test(p.SESSION_LOST) && /start CostMap again to get a new link/.test(p.SESSION_LOST));
assert.equal(p.NOT_SIGNED_IN, "This browser is not signed in.");

// Reference rows: a resource with only an upper bound shows "up to", never the dash of "not priced".
assert.equal(p.refAmount({ micro: 9520000, currency: "USD" }, null), "($9.52)");
assert.equal(p.refAmount(null, { micro: 25000000, currency: "USD" }), "(up to $25.00)");
assert.equal(p.refAmount({ micro: 1000000, currency: "EUR", converted: true }, { micro: 2000000, currency: "EUR", converted: true }), "(≈\u00a0€1.00 + up to ≈\u00a0€2.00)");
assert.equal(p.refAmount(null, null), "(—)");
assert.deepEqual(p.amountParts({ kind: "ref" }, { monthly: null, upTo: { micro: 25000000, currency: "USD" } }), { pre: "", main: "(up to $25.00)", extras: [] });

// Display currency: what GET /api/state says is in effect; EUR when it says nothing.
assert.equal(p.displayCurrency({ currency: "USD", settings: { currency: "" } }), "USD");
assert.equal(p.displayCurrency({ currency: "EUR", settings: { currency: "USD" } }), "EUR");
assert.equal(p.displayCurrency({ settings: { currency: "usd" } }), "USD", "an older server without the field: the setting");
assert.equal(p.displayCurrency({ settings: { currency: "" } }), "EUR");
assert.equal(p.displayCurrency({ currency: "GBP" }), "GBP", "all accounts share another currency");
assert.equal(p.displayCurrency({ currency: "<script>" }), "EUR");
assert.equal(p.displayCurrency(null), "EUR");
assert.equal(p.currencyParam("EUR"), "EUR");
assert.equal(p.currencyParam("USD"), "USD");
assert.equal(p.currencyParam("GBP"), "native");
// "native" is the third choice of the currency switch: each account in its own currency.
assert.equal(p.displayCurrency({ currency: "native", settings: { currency: "native" } }), "native");
assert.equal(p.displayCurrency({ currency: "NATIVE" }), "native");
assert.equal(p.displayCurrency({ settings: { currency: "Native" } }), "native");
assert.equal(p.currencyParam("native"), "native");
assert.equal(p.currencyWords("native"), "the currency of each account");
assert.equal(p.currencyWords("EUR"), "EUR");

// One total per currency: the amounts stand side by side and are never added.
const usdTotal = { micro: 2903030000, currency: "USD" }, eurTotal = { micro: 163550000, currency: "EUR" };
const mixedTotals = { monthly: { micro: 0, currency: "" }, by_currency: [
  { currency: "USD", monthly: usdTotal, up_to: { micro: 131240000, currency: "USD" }, saving: { micro: 106050000, currency: "USD" } },
  { currency: "EUR", monthly: eurTotal, up_to: { micro: 1400000, currency: "EUR" }, billed: { micro: 160870000, currency: "EUR" } }] };
assert.deepEqual(p.totalParts(mixedTotals, "monthly"), [usdTotal, eurTotal]);
assert.equal(p.fmtMoneyList(p.totalParts(mixedTotals, "monthly")), "$2,903.03 + €163.55");
assert.equal(p.fmtMoneyList(p.totalParts(mixedTotals, "up_to"), "up to "), "up to $131.24 + up to €1.40");
assert.equal(p.fmtMoneyList(p.totalParts(mixedTotals, "billed")), "€160.87");
assert.equal(p.fmtMoneyList(p.totalParts(mixedTotals, "saving")), "$106.05");
assert.deepEqual(p.totalParts(tree.totals, "monthly"), [tree.totals.monthly], "a single total is the one part");
assert.deepEqual(p.totalParts({ monthly: usdTotal }, "up_to"), []);
assert.deepEqual(p.totalParts(null, "monthly"), []);
assert.equal(p.fmtMoneyList([]), "");
const mixedTree = { currency: "", totals: mixedTotals, accounts: [
  { id: "a:1", kind: "account", label: "aws", basis: "list", monthly: usdTotal, children: [{ id: "a:1/c", kind: "category", label: "Compute", basis: "list", monthly: usdTotal, children: [
    { id: "a:1/k", kind: "kind", label: "Instances", basis: "list", monthly: usdTotal, children: [{ id: "r1", kind: "resource", label: "web", basis: "list", resource: "r1", monthly: usdTotal }] }] }] },
  { id: "a:2", kind: "account", label: "up", basis: "list", monthly: eurTotal, billed: { micro: 160870000, currency: "EUR" }, children: [{ id: "a:2/c", kind: "category", label: "Compute", basis: "list", monthly: eurTotal, children: [
    { id: "a:2/k", kind: "kind", label: "Servers", basis: "list", monthly: eurTotal, children: [{ id: "r2", kind: "resource", label: "web", basis: "list", resource: "r2", monthly: eurTotal }] }] }] }] };
assert.equal(p.mixedCurrencies(mixedTree), true);
assert.equal(p.mixedCurrencies(tree), false);
assert.ok(p.inTotals(mixedTree, "USD") && p.inTotals(mixedTree, "EUR") && !p.inTotals(mixedTree, "GBP") && !p.inTotals(mixedTree, ""));
assert.ok(p.inTotals(tree, tree.currency) && !p.inTotals(tree, "GBP"));
// A converted zero carries no "≈": it is the same zero in every currency.
assert.equal(p.fmtMoney({ micro: 0, currency: "USD", converted: true }), "$0.00");

const up = { micro: 27000000, currency: "USD" };
// "≈" never parts from its amount, nor an amount from its currency code: a no-break space joins them.
for (const text of [p.fmtMoney({ micro: 1, currency: "EUR", converted: true }), p.fmtMicro(5, "CHF"), p.fmtUnitPrice(0.5, "CHF"), p.refAmount(up, { micro: 5, currency: "EUR", converted: true }),
  p.fmtMoneyList([{ micro: 1e6, currency: "EUR", converted: true }, { micro: 1e6, currency: "CHF" }])]) {
  assert.ok(!/≈ /.test(text) && !/[0-9] [A-Z]{3}/.test(text), `a line could break inside ${JSON.stringify(text)}`);
}

// The detail panel: a cost line in the currency of its account, with the amount in the currency shown next to it
// when that is another one; the saving of a finding as the Findings tab shows it; and the hint whenever the two
// currencies differ, whatever the amounts are.
const usdLine = { amount_micro: 335800000, currency: "USD", basis: "list" };
assert.equal(p.lineAmount(usdLine, { micro: 309493088, currency: "EUR", converted: true }), "$335.80 (≈\u00a0€309.49)");
assert.equal(p.lineAmount(usdLine, { micro: 335800000, currency: "USD" }), "$335.80");
assert.equal(p.lineAmount(usdLine, undefined), "$335.80");
assert.equal(p.lineAmount({ amount_micro: 2030000, currency: "USD", basis: "usage", upper_bound: true }, { micro: 1870968, currency: "EUR", converted: true }), "up to $2.03 (≈\u00a0€1.87)");
assert.equal(p.lineAmount({ amount_micro: 0, currency: "USD", basis: "free" }, { micro: 0, currency: "EUR" }), "$0.00 (€0.00)");
assert.equal(p.lineAmount({ amount_micro: 0, currency: "USD", basis: "none" }, null), "—");
const finding = { saving_micro: 12500000, currency: "USD", saving_kind: "estimate" };
assert.equal(p.savingText(finding, { micro: 11520737, currency: "EUR", converted: true }), "Possible saving: up to ≈\u00a0€11.52 per month (estimated from list prices)");
assert.equal(p.savingText(finding, { micro: 12500000, currency: "USD" }), "Possible saving: up to $12.50 per month (estimated from list prices)");
assert.equal(p.savingText(finding, null), "Possible saving: up to $12.50 per month (estimated from list prices)", "an answer without savings falls back to the finding");
assert.equal(p.savingText({ saving_micro: 5e6, currency: "USD", saving_kind: "upper" }, { micro: 5e6, currency: "USD" }), "Possible saving: up to $5.00 per month (an upper bound, not in the saving total)");
assert.equal(p.savingText({ saving_micro: 0 }, null), "");
assert.equal(p.currencyHint({ currency: "EUR", account_currency: "USD" }), "Shown in EUR: amounts with “≈” are converted from USD, the currency of the account, at the ECB reference rate. Each cost line shows its amount in USD first.");
assert.equal(p.currencyHint({ currency: "EUR", account_currency: "USD", monthly: { micro: 0, currency: "EUR" } }), p.currencyHint({ currency: "EUR", account_currency: "USD" }), "a zero estimate has the hint too");
assert.equal(p.currencyHint({ currency: "USD", account_currency: "USD" }), "");
assert.equal(p.currencyHint({}), "");

// Every form control gets a name.
assert.equal(p.controlName("Sort by"), "sort-by");
assert.equal(p.controlName("AWS profile"), "aws-profile");
assert.equal(p.controlName(""), "field");
assert.equal(p.DEMO_NOTE, "The demo cannot connect real accounts. Run costmap without demo to connect one.");

// Billed so far: named accounts when not every account reports a billed amount.
const b = (label, cur) => ({ label, billed: cur ? { micro: 1, currency: cur } : undefined });
assert.deepEqual(p.billedScope({ currency: "EUR", accounts: [b("Demo AWS"), b("Demo UpCloud", "EUR")] }), { only: "Demo UpCloud", others: "no billed amount is read for the other account" });
assert.deepEqual(p.billedScope({ currency: "EUR", accounts: [b("a"), b("b"), b("up-1", "EUR"), b("up-2", "EUR"), b("up-3", "EUR")] }), { only: "up-1, up-2 and up-3", others: "no billed amount is read for the other accounts" });
assert.deepEqual(p.billedScope({ currency: "EUR", accounts: [b("gbp", "GBP"), b("up", "EUR")] }), { only: "up", others: "the other account is not in this amount" });
assert.deepEqual(p.billedScope({ currency: "EUR", accounts: [b("up", "EUR"), b("up2", "EUR")] }), { only: "", others: "" });
assert.deepEqual(p.billedScope({ currency: "EUR", accounts: [b("a"), b("b")] }), { only: "", others: "" });

// Not scanned entries: an entry that only concerns information beside the estimate is not shown as a failure.
assert.equal(p.gapBadgeClass("info"), "plain");
assert.equal(p.gapBadgeClass("skipped"), "plain");
assert.equal(p.gapBadgeClass("unavailable"), "plain");
for (const st of ["denied", "error", "partial", "something-new", ""]) assert.equal(p.gapBadgeClass(st), "bad", st);
assert.equal(p.gapWord("info"), "information only");
assert.equal(p.gapWord("denied"), "denied");

// Advisor preview: the size is an estimate made on this computer; an unknown price is not shown as $0.00.
assert.equal(p.previewSize({ input_tokens: 1842, tokens_exact: false }), "about 1,842 input tokens (estimated on this computer)");
assert.equal(p.previewSize({ input_tokens: 1842, tokens_exact: true }), "about 1,842 input tokens (estimated on this computer)", "nothing is counted before consent");
assert.equal(p.previewCost({ cost_usd: 0.0231 }), "about $0.0231 at list price, charged by the AI service");
assert.equal(p.previewCost({ cost_usd: 0 }), "not known for this model");
assert.equal(p.previewCost({}), "not known for this model");

// Detail panel: the reason the server derived is shown, and a priced resource with a part without a price says "partly".
assert.equal(p.notPricedNotice({ resource: {}, monthly: { micro: 5000000, currency: "EUR" }, not_priced_reason: "Licence: no core count." }), "Partly not priced: Licence: no core count.");
assert.equal(p.notPricedNotice({ resource: { not_priced_reason: "Spot." }, not_priced_reason: "Spot." }), "Not priced: Spot.");
assert.equal(p.notPricedNotice({ resource: { not_priced_reason: "Spot." } }), "Not priced: Spot.", "an older server without the field");
assert.equal(p.notPricedNotice({ resource: {} }), "Not priced: no price information.");
assert.equal(p.notPricedNotice({ resource: {}, monthly: { micro: 1, currency: "USD" } }), "");
// Nothing but an upper bound is not "not priced": the panel shows "up to X (upper bound, not in the total)".
const bound = { micro: 110000, currency: "USD" };
assert.equal(p.notPricedNotice({ resource: {}, up_to: bound }), "");
assert.equal(p.upToText({ resource: {}, up_to: bound }), "up to $0.11");
assert.equal(p.upToText({ resource: {}, monthly: { micro: 5000000, currency: "USD" }, up_to: bound }), "+ up to $0.11");
assert.equal(p.upToText({ resource: {}, up_to: { micro: 101382, currency: "EUR", converted: true } }), "up to ≈\u00a0€0.10");
assert.equal(p.upToText({ resource: {}, up_to: { micro: 100, currency: "EUR", converted: true } }), "up to <€0.01");
assert.equal(p.upToText({ resource: {}, monthly: { micro: 5000000, currency: "USD" } }), "");
assert.equal(p.upToText(null), "");
assert.equal(p.UPPER_NOTE, "upper bound, not in the total");
// With a reason the resource is not priced, whatever its bound: the reason is shown.
assert.equal(p.notPricedNotice({ resource: {}, up_to: bound, not_priced_reason: "Spot." }), "Not priced: Spot.");

// The quantity of a cost line: the unit is the one GET /api/resource gives for that quantity (line_units).
assert.equal(p.lineQuantity({ quantity: 2, unit: "Availability Zone" }, "Availability Zones"), "2 Availability Zones");
assert.equal(p.lineQuantity({ quantity: 1, unit: "instance" }, "instance"), "1 instance");
assert.equal(p.lineQuantity({ quantity: 1284.6, unit: "GB" }, "GB"), "1,284.6 GB");
assert.equal(p.lineQuantity({ quantity: 2, unit: "Availability Zone" }), "2 Availability Zone", "an older server without line_units: the unit of the line");
assert.equal(p.lineQuantity({ quantity: 3, unit: "" }, ""), "3");

// "Attached to": the names come with the detail itself, so the panel needs no tree to show them.
assert.deepEqual(p.attachedToList({ resource: { attached_to: ["arn:i-1"] }, attached_to: [{ id: "x", kind: "ref", label: "api-1", type: "m5.xlarge", resource: "arn:i-1" }] }),
  [{ label: "api-1", type: "m5.xlarge", resource: "arn:i-1" }]);
assert.deepEqual(p.attachedToList({ resource: { attached_to: ["arn:gone"] }, attached_to: [{ id: "x", kind: "ref", label: "arn:gone" }] }),
  [{ label: "arn:gone", type: "", resource: "" }], "an id that is in no scan is text, not a link");
assert.deepEqual(p.attachedToList({ resource: { attached_to: ["arn:i-1"] } }), [{ label: "arn:i-1", type: "", resource: "arn:i-1" }], "an older server: the ids");
assert.deepEqual(p.attachedToList({ resource: {} }), []);
assert.deepEqual(p.attachedToList(null), []);


// ---------------------------------------------------------------- the frame: routes, badges, navigation

// Every page has an address, and the address leads back to the same page.
const routes = [
  ["", { page: "overview", acct: "" }], ["#/", { page: "overview", acct: "" }], ["#/findings", { page: "findings", acct: "" }],
  ["#/a/aws-1a2b3c", { page: "overview", acct: "aws-1a2b3c" }], ["#/a/aws-1a2b3c/notscanned", { page: "notscanned", acct: "aws-1a2b3c" }],
  ["#/a/aws-1a2b3c/list?kind=aws.ec2.instance&zone=eu-central-1a", { page: "list", acct: "aws-1a2b3c", params: { kind: "aws.ec2.instance", zone: "eu-central-1a" } }],
  ["#/r/" + encodeURIComponent("arn:aws:ec2:eu-central-1:1:instance/i-1"), { page: "resource", id: "arn:aws:ec2:eu-central-1:1:instance/i-1" }],
  ["#/costs?r=" + encodeURIComponent("arn:x/y"), { page: "resource", id: "arn:x/y" }], ["#/connect", { page: "add", provider: "" }],
  ["#/add/upcloud", { page: "add", provider: "upcloud" }], ["#/add/other", { page: "add", provider: "" }], ["#/settings", { page: "settings" }],
  ["#/scan", { page: "scan", acct: "" }], ["#/a/x/scan", { page: "scan", acct: "x" }], ["#/nonsense", { page: "overview" }], ["#/r/", { page: "overview" }],
];
for (const [hash, want] of routes) {
  const r = p.parseRoute(hash);
  for (const k of Object.keys(want)) assert.deepEqual(r[k], want[k], `parseRoute(${hash}).${k}`);
}
for (const [page, acct, params] of [["overview", "", {}], ["findings", "a1", {}], ["list", "a1", { kind: "aws.ebs.volume", q: "a b&c" }], ["list", "", { cat: "storage" }],
  ["resource", "arn:aws:s3:::bucket/x", {}], ["add", "aws", {}], ["scan", "", {}], ["scan", "a1", {}], ["settings", "", {}]]) {
  const r = p.parseRoute(p.href(page, acct, params));
  assert.equal(r.page, page, `href(${page}) round trip`);
  if (page === "resource") assert.equal(r.id, acct); else if (page === "add") assert.equal(r.provider, acct); else if (page !== "settings") assert.equal(r.acct, acct);
  assert.deepEqual(r.params, params, `href(${page}) keeps its query`);
}
assert.equal(p.href("list", "a1", { kind: "", zone: null }), "#/a/a1/list", "empty parameters are left out");

assert.deepEqual(["Demo AWS", "prod-aws", "upcloud", "", "x", "Shop prod EU"].map(p.initials), ["DA", "PA", "UP", "?", "X", "SP"]);
// The state bar of a badge.
const ok = { last_scan: "2026-11-29T21:00:00Z", gaps: 0 };
assert.equal(p.accountHealth(ok, { not_priced: 0 }), "ok");
assert.equal(p.accountHealth({ ...ok, gaps: 2 }, {}), "partial");
assert.equal(p.accountHealth(ok, { not_priced: 1 }), "partial", "not priced items make the bar amber");
assert.equal(p.accountHealth(ok, { at_least: true }), "partial");
assert.equal(p.accountHealth(ok, {}, "failed"), "failed");
assert.equal(p.accountHealth({ ...ok, scanning: true }, {}, "failed"), "scanning");
assert.equal(p.accountHealth({ ...ok, last_error: "token expired" }, {}), "failed", "a failure the server remembers survives a reload");
assert.equal(p.accountHealth({ ...ok, last_error: "token expired" }, {}, "done"), "ok", "a scan that ended well in this session wins");
assert.equal(p.accountHealth({ last_scan: "0001-01-01T00:00:00Z" }, null), "never");
assert.equal(p.healthWords("partial"), "scanned with gaps or items that are not priced");

// The navigation of an account: its counts come from the tree, and every kind row has its id.
const aws = p.accountNode(tree, "aws-1a2b3c");
assert.ok(aws, "the fixture has the AWS account");
const counts = p.navCounts(aws);
assert.ok(counts.findings > 0 && counts.notPriced > 0 && counts.notScanned > 0, JSON.stringify(counts));
assert.equal(counts.notPriced, aws.children.find((c) => c.kind === "notpriced").children.length);
for (const c of p.categoriesOf(aws)) {
  assert.ok(p.categoryKey(c.id), "category key of " + c.id);
  for (const k of c.children) assert.ok(/^aws\./.test(p.kindKey(k.id)), "kind key of " + k.id);
}
assert.equal(p.kindKey("a:x/c:compute/k:aws.ec2.instance"), "aws.ec2.instance");
assert.equal(p.categoryKey("a:x/c:compute"), "compute");
assert.equal(p.hoursFor("Demo AWS 730; Demo UpCloud 672 for server plans, 720 otherwise", "Demo UpCloud"), "672 for server plans, 720 otherwise");
assert.equal(p.hoursFor("AWS 730", ""), "AWS 730");

// ---------------------------------------------------------------- lists

// A list holds the resource rows of its kinds and nothing else: attached items are in the detail, not rows.
const kindRows = p.categoriesOf(aws).flatMap((c) => c.children).map((k) => ({ node: k, account: "aws-1a2b3c", accountLabel: aws.label }));
const listed = p.listRows(kindRows, { showFree: true });
assert.ok(listed.rows.length > 5);
assert.ok(listed.rows.every((r) => r.n.kind === "resource"), "only resource rows");
assert.equal(listed.rows.length, listed.all);
const hidden = p.listRows(kindRows, {});
assert.equal(hidden.rows.length + hidden.hiddenFree, hidden.all, "free rows are hidden and counted");
assert.ok(hidden.rows.every((r) => !p.freeRow(r.n)));
assert.equal(p.freeRow({ basis: "free" }), true);
assert.equal(p.freeRow({ basis: "free", badges: ["stopped"] }), false, "a free row with a finding stays");
assert.equal(p.freeRow({ basis: "free", up_to: { micro: 1, currency: "USD" } }), false, "a free row with an upper bound stays");
// Sorted by cost: high to low, rows without an amount last; by name: A to Z; the other way round on request.
const amounts = listed.rows.map((r) => (r.n.monthly ? r.n.monthly.micro : null));
const priced = amounts.filter((x) => x !== null);
assert.deepEqual(priced, [...priced].sort((a, b) => b - a));
assert.ok(amounts.indexOf(null) < 0 || amounts.slice(amounts.indexOf(null)).every((x) => x === null), "rows without an amount come last");
const names = p.listRows(kindRows, { showFree: true, sort: "name" }).rows.map((r) => r.n.label.toLowerCase());
assert.deepEqual(names, [...names].sort());
assert.deepEqual(p.listRows(kindRows, { showFree: true, sort: "name", dir: "desc" }).rows.map((r) => r.n.label.toLowerCase()), [...names].sort().reverse());
// Filters and search.
const zone = listed.options.zones[0];
assert.ok(p.listRows(kindRows, { showFree: true, zone }).rows.every((r) => r.n.zone === zone));
assert.ok(p.listRows(kindRows, { showFree: true, finding: "*" }).rows.every((r) => r.n.badges && r.n.badges.length));
assert.equal(p.listRows(kindRows, { q: "no-such-thing-anywhere" }).rows.length, 0);
// The charts rank only amounts in one currency, and never more than asked for.
const top = p.topBy(p.resourceRows(p.categoriesOf(aws)), 3, "USD");
assert.equal(top.length, 3);
assert.ok(top[0].monthly.micro >= top[1].monthly.micro && top[1].monthly.micro >= top[2].monthly.micro);
assert.equal(p.topBy([{ label: "a", monthly: { micro: 5, currency: "EUR" } }, { label: "b", monthly: { micro: 9, currency: "USD" } }], 5, "USD").length, 1);

// ---------------------------------------------------------------- the detail: diagram, history, report

const usd = (micro, extra) => ({ micro, currency: "USD", ...extra });
const detail = {
  resource: { id: "arn:i-1", name: "api-1", kind_label: "EC2 instances", type: "m5.xlarge", zone: "eu-central-1a", state: "running",
    lines: [
      { component: "Instance hours", quantity: 1, unit: "instance", unit_price: 0.23, hours: 730, amount_micro: 167900000, currency: "USD", basis: "list", formula: "1 x $0.23/h x 730 h", source: "AWS Price List.", price_date: "2026-11-29" },
      { component: "Data transfer out (upper bound)", quantity: 128.4, unit: "GB", unit_price: 0.09, amount_micro: 11556000, currency: "USD", basis: "usage", upper_bound: true, window: "last 30 days", formula: "128.4 GB x $0.09", source: "AWS Price List" },
      { component: "Licence", quantity: 1, unit: "licence", currency: "USD", basis: "none" },
    ],
    findings: [{ badge: "idle", title: "Looks idle", evidence: "CPU 2%", saving_micro: 167900000, currency: "USD", saving_kind: "estimate" }],
    usage: { days: 14, cpu_avg: 42.3, cpu_max: 91.4 } },
  monthly: usd(167900000), up_to: usd(11556000), with_attached: usd(176590000), account_name: "Prod", currency: "USD", account_currency: "USD",
  line_amounts: [usd(167900000), usd(11556000), null], line_units: ["instance", "GB", "licence"], savings: [usd(167900000)],
  attached: [{ kind: "ref", label: "api-1-root", type: "gp3", monthly: usd(8690000), ref_to: "→ Storage", resource: "arn:vol-1" }, { kind: "ref", label: "snap", up_to: usd(1000000), resource: "arn:snap-1" }],
};
const comp = p.compositionOf(detail);
assert.deepEqual(comp.counted.map((x) => [x.label, x.money.micro, x.own]), [["Instance hours", 167900000, true], ["api-1-root", 8690000, false]]);
assert.deepEqual(comp.bounds.map((x) => [x.label, x.money.micro]), [["Data transfer out (upper bound)", 11556000], ["snap", 1000000]], "upper bounds are apart");
assert.equal(comp.total.micro, 176590000, "the total is the server's, with attached items and without upper bounds");
assert.equal(comp.max, 167900000);
assert.equal(p.compositionOf({ resource: { lines: [] }, monthly: usd(5) }).total.micro, 5, "without attached items: the estimate itself");

const hist = { currency: "USD", points: [
  { time: "2026-10-26T08:00:00Z", present: false },
  { time: "2026-11-02T08:00:00Z", present: true, monthly: usd(150000000) },
  { time: "2026-11-09T08:00:00Z", present: true, monthly: usd(167900000), up_to: usd(9000000) },
  { time: "2026-11-16T08:00:00Z", present: true } ] };
const hv = p.historyView(hist);
assert.deepEqual(hv.points.map((x) => x.micro), [150000000, 167900000], "only scans that held the resource with an estimate");
assert.equal(hv.scans, 4);
assert.deepEqual(p.niceScale(167900000), { top: 200000000, step: 50000000 });
assert.deepEqual(p.niceScale(0), { top: 1000000, step: 250000 });
for (const m of [1, 999, 1234567, 99999999999]) { const s = p.niceScale(m); assert.ok(s.top >= m && s.top / s.step <= 5 && s.top / s.step >= 1, `niceScale(${m})`); }
assert.equal(p.fmtAxis(12000000000, "EUR"), "€12K");
assert.equal(p.fmtAxis(50000000, "USD"), "$50");
assert.equal(p.fmtDay("2026-11-02T08:00:00Z"), "2 Nov");

const rep = p.reportOf(detail, hist, { now: Date.parse("2026-11-30T09:00:00Z"), notCovered: "No estimate covers taxes." });
const text = p.reportText(rep);
for (const want of ["api-1", "Estimate: $167.90 per month, at list price.", "Plus up to $11.56 (upper bound, not in the total).",
  "Instance hours: $167.90; 1 instance at $0.23 per hour for 730 hours; formula 1 x $0.23/h x 730 h; list price; source: AWS Price List; price data of 2026-11-29.",
  "up to $11.56", "measured, last 30 days, upper bound, not in the total", "With attached items: $176.59 per month.", "api-1-root (gp3): $8.69, counted under Storage.",
  "snap: up to $1.00", "Estimate in 2 stored scans: $150.00 on 2026-11-02, $167.90 on 2026-11-09.", "2 stored scans did not hold this resource",
  "[idle] Looks idle. CPU 2%. Possible saving: up to $167.90 per month (estimated from list prices).", "CPU average: 42.3%.", "No estimate covers taxes.", p.SCOPE_NOTE]) {
  assert.ok(text.includes(want), "the report says: " + want + "\n---\n" + text);
}
assert.ok(!/ /.test(text), "the copied text has plain spaces");
assert.ok(!/your bill|you pay|you will save/i.test(text));
assert.ok(p.reportText(p.reportOf(detail, { currency: "USD", points: [hist.points[1]] })).includes(p.ONE_SCAN), "one scan: the sentence instead of a chart");
assert.ok(!p.reportText(p.reportOf(detail, null)).includes("OVER TIME"), "no history yet: no section about it");
// A resource with nothing but an upper bound is not "not priced".
const boundText = p.reportText(p.reportOf({ resource: { name: "logs", lines: [] }, up_to: usd(2320000) }, null));
assert.ok(boundText.includes("Only an upper bound: up to $2.32 (upper bound, not in the total)."), boundText);
assert.ok(!boundText.includes("Not priced"), boundText);

// ---------------------------------------------------------------- the static demo of the website

// Only the meta tag of the bundle's index.html switches the static mode on; a page without it is the local page.
const docWith = (meta) => ({ querySelector: (sel) => (sel === 'meta[name="costmap-mode"]' && meta ? { getAttribute: (a) => (a === "content" ? meta : null) } : null) });
assert.equal(p.pageMode(docWith(null)), "", "the local page has no tag");
assert.equal(p.pageMode(docWith("static-demo")), "static-demo");
assert.equal(p.pageMode(docWith("Static-Demo")), "", "only the exact value");
assert.equal(p.pageMode(docWith("live")), "");
assert.equal(p.pageMode(null), "");
assert.equal(p.pageMode({}), "");

// Without the tag every request goes to CostMap as before: writes are sent, with their method and body.
const writes = [["POST", "/api/accounts/check", { provider: "aws", aws_profile: "prod" }], ["POST", "/api/accounts", { provider: "aws", name: "prod" }],
  ["DELETE", "/api/accounts/aws-1", undefined], ["POST", "/api/scan", {}], ["POST", "/api/scan/cancel", {}], ["PUT", "/api/settings", { currency: "USD" }],
  ["POST", "/api/license", { key: "CM1.x" }], ["DELETE", "/api/license", undefined], ["POST", "/api/advisor/run", { consent: true, redact: true }], ["POST", "/api/data/delete", {}]];
const demoIndex = { resources: { "arn:aws:ec2:eu-central-1:123456789012:instance/i-1": "0123456789abcdef", "uuid-1": "fedcba9876543210" }, accounts: { "demo-aws": "00000000000000aa" } };
for (const [m, path, body] of writes) {
  const live = p.requestPlan("", m, path, body, null);
  assert.deepEqual(live, { url: path, options: p.requestOptions(m, body) }, `the local page sends ${m} ${path}`);
  assert.equal(live.options.method, m);
  assert.equal(live.options.headers["Content-Type"], "application/json");
  if (body !== undefined) assert.equal(live.options.body, JSON.stringify(body));
  // The static demo sends no write at all.
  assert.deepEqual(p.requestPlan("static-demo", m, path, body, demoIndex), { blocked: true }, `the static demo does not send ${m} ${path}`);
}
assert.deepEqual(p.requestPlan("", "GET", "/api/view?currency=EUR", undefined, null), { url: "/api/view?currency=EUR", options: p.requestOptions("GET", undefined) });
assert.deepEqual(p.requestPlan("other", "GET", "/api/state", undefined, demoIndex).url, "/api/state", "an unknown mode is the local page");

// In the static demo every GET of the page reads its file, relative to the page; what the demo has no file for is
// not fetched at all.
const id1 = "arn:aws:ec2:eu-central-1:123456789012:instance/i-1";
const files = [
  ["/api/state", "data/state.json"], ["/api/gaps", "data/gaps.json"], ["/api/policy", "data/policy.json"],
  ["/api/view?currency=EUR", "data/view.EUR.json"], ["/api/view?currency=native", "data/view.native.json"], ["/api/findings?currency=USD", "data/findings.USD.json"],
  ["/api/resource?id=" + encodeURIComponent(id1) + "&currency=USD", "data/resource/0123456789abcdef.USD.json"],
  ["/api/history?id=" + encodeURIComponent(id1) + "&currency=native", "data/history/0123456789abcdef.native.json"],
  ["/api/history?id=uuid-1&currency=EUR", "data/history/fedcba9876543210.EUR.json"],
  ["/api/history?account=demo-aws&currency=EUR", "data/account/00000000000000aa.EUR.json"],
  ["/api/export?format=csv", "data/export.csv"], ["/api/export?format=json", "data/export.json"], ["/api/export?format=lines-json", "data/export-lines.json"],
  ["/api/resource?id=" + encodeURIComponent("arn:not-in-the-demo") + "&currency=EUR", ""], ["/api/resource?id=" + encodeURIComponent(id1) + "&currency=GBP", ""],
  ["/api/resource?id=constructor&currency=EUR", ""], ["/api/history?account=__proto__&currency=EUR", ""], ["/api/view?currency=EUR&account=demo-aws", ""],
  ["/api/advisor/preview?redact=true", ""], ["/api/events", ""], ["/api/export?format=xml", ""], ["/elsewhere", ""],
];
for (const [path, want] of files) {
  assert.equal(p.staticFile(path, demoIndex), want, `staticFile(${path})`);
  const plan = p.requestPlan("static-demo", "GET", path, undefined, demoIndex);
  if (want) {
    assert.equal(plan.url, want);
    assert.ok(!/^\/|\/\/|\.\./.test(plan.url), "a relative path inside the bundle: " + plan.url);
    assert.equal(plan.options.method, "GET");
  } else assert.deepEqual(plan, { missing: true }, path);
}
assert.equal(p.staticFile("/api/resource?id=x&currency=EUR", { resources: { x: "../../etc/passwd" } }), "", "a file name from the index is a stem, never a path");
assert.equal(p.exportHref("", "csv"), "/api/export?format=csv", "the local page exports through CostMap");
assert.equal(p.exportHref("static-demo", "lines-json"), "data/export-lines.json");
assert.equal(p.EARLY_ACCESS_HREF, "/costmap/#install", "the landing page of the website, not a file of the bundle");
assert.equal(p.DEMO_TEXT, "This is a demo with made-up data. Install CostMap to see your own accounts.");
assert.equal(p.DEMO_STRIP, "Demo with made-up accounts. Nothing here is real.");
// A static page cannot say how long ago a made-up scan was: it names it by its date.
assert.deepEqual(p.accountFacts(scanned, now, true), ["AWS 123456789012", "profile prod", "made-up scan of 2026-11-29: 83 resources, 1 gap"]);


// ---------------------------------------------------------------- the resource page: conclusion, tabs, prices

// The one line under the numbers is made from the detail alone: the estimate, CPU, attachment, findings.
const ec2r = { monthly: { micro: 33290000, currency: "USD" }, currency: "USD", resource: { kind: "aws.ec2.instance", lines: [{ basis: "list", amount_micro: 33290000, currency: "USD" }],
  usage: { days: 14, cpu_avg: 31.2 }, findings: [{ badge: "oversized" }] } };
assert.equal(p.conclusionOf(ec2r), "$33.29 a month. CPU 31% on average over 14 days. 1 finding: oversized.");
const diskr = { monthly: { micro: 9520000, currency: "EUR" }, resource: { kind: "aws.ebs.volume" } };
assert.equal(p.conclusionOf(diskr), "€9.52 a month. Not attached to any server.");
assert.equal(p.conclusionOf({ monthly: { micro: 9520000, currency: "EUR" }, attached_to: [{ label: "web-1", resource: "i-1" }], resource: { kind: "aws.ebs.volume", attached_to: ["i-1"] } }), "€9.52 a month. Attached to web-1.");
assert.equal(p.conclusionOf({ up_to: { micro: 2320000, currency: "USD" }, resource: {} }), "Up to $2.32 a month, an upper bound.", "nothing but an upper bound is not \"not priced\"");
assert.equal(p.conclusionOf({ resource: { not_priced_reason: "Spot" } }), "Not priced.");
assert.equal(p.conclusionOf({ monthly: { micro: 1e6, currency: "USD" }, resource: { usage: { days: 14, cpu_avg: 0.4 } } }), "$1.00 a month. CPU <1% on average over 14 days.", "a small share is not rounded to zero");
assert.equal(p.conclusionOf({ monthly: { micro: 1e6, currency: "EUR", converted: true }, up_to: { micro: 2e6, currency: "EUR", converted: true }, resource: { findings: [{ badge: "idle" }, { badge: "old" }, { badge: "idle" }] } }),
  "≈ €1.00 a month + up to ≈ €2.00. 3 findings: idle, old.");

// Tabs: only those with something to show; the address picks one, an unknown one falls back to the first.
assert.deepEqual(p.tabsFor(ec2r, false), ["cost", "time", "usage", "findings", "ai"]);
assert.deepEqual(p.tabsFor(diskr, false), ["cost", "time", "ai"], "a disk without measurements, prices or findings still has the AI review tab");
assert.deepEqual(p.tabsFor(diskr, true), ["cost", "time", "ai"], "the AI review has its own tab; Findings only with rule findings");
assert.deepEqual(p.tabsFor({ resource: { usage: { days: 30, extra: { net_days: 30 } } }, alternatives: [{ current: true }] }, false), ["cost", "time", "prices", "ai"], "net_days alone is no measurement");
assert.equal(p.pickTab("prices", ["cost", "time", "prices"]), "prices");
assert.equal(p.pickTab("prices", ["cost", "time"]), "cost");
assert.equal(p.pickTab(undefined, ["cost"]), "cost");
assert.deepEqual(p.TABS.map((t) => t[0]), ["cost", "time", "usage", "prices", "findings", "ai"]);
assert.deepEqual(p.parseRoute("#/r/" + encodeURIComponent("arn:aws:ec2:x:1:instance/i-1") + "?tab=prices"),
  { page: "resource", acct: "", id: "arn:aws:ec2:x:1:instance/i-1", provider: "", params: { tab: "prices" } }, "the tab is part of the address");
assert.equal(p.href("resource", "a/b", { tab: "prices" }), "#/r/a%2Fb?tab=prices");

// Prices: grouped in a fixed order, the current option first, the differences as the server computed them.
const pv = p.pricesView({ currency: "EUR", alternatives: [
  { label: "Hetzner CCX13", type: "CCX13", group: "eu-cloud", shown: { micro: 42990000, currency: "EUR" }, diff: { micro: -40960000, currency: "EUR", converted: true }, diff_pct: -48.8, price_date: "2026-11-21" },
  { label: "m5.large", group: "region", region: "us-east-1", shown: { micro: 64588000, currency: "EUR", converted: true }, diff: { micro: -19362000, currency: "EUR", converted: true }, diff_pct: -23.1 },
  { label: "m5.large", group: "region", region: "eu-central-1", current: true, shown: { micro: 83950000, currency: "EUR", converted: true } },
  { label: "m5.xlarge", group: "size", shown: { micro: 167900000, currency: "EUR", converted: true }, diff: { micro: 83950000, currency: "EUR", converted: true }, diff_pct: 100 },
] });
assert.deepEqual(pv.groups.map((g) => g.key), ["region", "size", "eu-cloud"]);
assert.equal(pv.groups[0].rows[0].current, true, "the current option leads its group");
assert.equal(pv.max, 167900000);
assert.equal(pv.eu.price_date, "2026-11-21");
assert.deepEqual(p.pricesView({}).groups, [], "no alternatives, no rows");
assert.equal(p.diffText(pv.current), "now");
assert.equal(p.diffText(pv.groups[0].rows[1]), "≈ −€19.36 (−23.1%)");
assert.equal(p.diffText(pv.groups[1].rows[0]), "≈ +€83.95 (+100%)");
assert.equal(p.diffText({ diff: { micro: -40960000, currency: "EUR" }, diff_pct: -48.8 }), "−€40.96 (−48.8%)", "no conversion, no \"≈\"");
assert.equal(p.diffText({ diff: { micro: 0, currency: "EUR" } }), "same");
assert.equal(p.diffText({ shown: { micro: 1, currency: "USD" } }), "—", "an option in another currency is not compared");
assert.equal(p.diffText({ diff: { micro: -3000, currency: "EUR", converted: true }, diff_pct: -0.1 }), "−<€0.01 (−0.1%)", "below a cent: no \"≈\"");
assert.equal(p.memText(16), "16 GiB");
assert.equal(p.memText(0.5), "0.5 GiB");
assert.equal(p.memText(0), "—");

// The stored example answer of the AI review in the static demo, by the stem the index names; none, no file.
assert.equal(p.staticFile("/api/advisor/example?id=" + encodeURIComponent(id1), Object.assign({}, demoIndex, { advice: { [id1]: "0123456789abcdef" } })), "data/advice/0123456789abcdef.json");
assert.equal(p.staticFile("/api/advisor/example?id=" + encodeURIComponent(id1), demoIndex), "");
assert.equal(p.staticFile("/api/advisor/example?id=x", { advice: { x: "../x" } }), "");

// The donuts. Shares are whole percents that add up to 100; a share under half a percent reads "<1%"; a value that
// is not positive has none.
assert.deepEqual(p.donutShares([918, 653, 236, 933, 66, 3]), ["33%", "23%", "9%", "33%", "2%", "<1%"]);
assert.deepEqual(p.donutShares([1, 1, 1]), ["34%", "33%", "33%"], "largest remainder, first wins a tie");
assert.deepEqual(p.donutShares([5, 0, -2, 5]), ["50%", "", "", "50%"]);
assert.deepEqual(p.donutShares([0, 0]), ["", ""]);
const sumOf = (xs) => xs.reduce((s, x) => s + (parseInt(x, 10) || 0), 0);
for (const vs of [[1, 2, 3], [999, 1, 1, 1], [7, 7, 7, 7, 7, 7], [153235375, 240759332, 8688510]]) assert.equal(sumOf(p.donutShares(vs)), 100, "shares of " + vs);
// Arcs: clockwise from the top, in order, the last ends at the top, a small value keeps its minimum.
{
  const arcs = p.donutArcs([918, 653, 0, 3], 0.012);
  assert.equal(arcs[2], null, "no arc for zero");
  assert.equal(arcs[0][0], 0);
  assert.equal(arcs[3][1], 1);
  assert.equal(arcs[1][0], arcs[0][1], "the arcs follow each other");
  assert.equal(arcs[3][0], arcs[1][1], "a value without an arc leaves no hole");
  assert.ok(Math.abs(arcs[3][1] - arcs[3][0] - 0.012) < 1e-9, "the small value gets its minimum");
  assert.ok(Math.abs((arcs[0][1] - arcs[0][0]) / (arcs[1][1] - arcs[1][0]) - 918 / 653) < 1e-9, "the others keep their proportion");
  assert.deepEqual(p.donutArcs([0, -1], 0.01), [null, null]);
  assert.deepEqual(p.donutArcs([5], 0.01), [[0, 1]]);
}
// A slice: two arcs and two straight edges; the gap has the same width at both radii.
{
  const d = p.arcPath(92, 92, 66, 90, 0, 0.25, 2);
  assert.match(d, /^M[\d. ]+A90 90 0 0 1 [\d. ]+L[\d. ]+A66 66 0 0 0 [\d. ]+Z$/);
  const nums = d.match(/-?\d+\.\d+/g).map(Number);
  assert.ok(Math.abs(nums[0] - 93) < 0.02 && Math.abs(nums[nums.length - 2] - 93) < 0.02, "1 px gap on each side, at both radii: " + d);
  assert.match(p.arcPath(92, 92, 66, 90, 0, 0.75, 2), /A90 90 0 1 1/, "the large-arc flag past half the circle");
}
// Folding: at most max parts, the max-1 largest kept in their order, the rest apart.
assert.deepEqual(p.foldParts([1, 5, 3, 2, 4, 6, 0.5], 6, (x) => x), { kept: [5, 3, 2, 4, 6], rest: [1, 0.5] });
assert.deepEqual(p.foldParts([3, 1, 2], 6, (x) => x), { kept: [3, 1, 2], rest: [] });
assert.equal(p.DONUT_MAX, 6);
// The colour of a category is fixed by the category, the same on every page; "Other" is the grey slot 0.
assert.deepEqual(Object.keys(p.CATEGORY_SLOT), ["compute", "storage", "network", "databases", "containers", "other"]);
assert.equal(p.CATEGORY_SLOT.other, 0);
assert.equal(new Set(Object.values(p.CATEGORY_SLOT)).size, 6, "every category its own colour");

console.log("pure helpers: ok");

// The open edition names the official build with one link, never as a request of the page.
assert.equal(p.PRO_URL, "https://moveinfra.eu/costmap/");
assert.equal(p.PRO_TEXT, "Available in CostMap Pro (the official build)");
assert.equal(p.accountsWord(1), "1 account");
assert.equal(p.accountsWord(2), "2 accounts");

// Adding an account. UpCloud: the page of the Control Panel where tokens are made, and the one line of advice.
assert.equal(p.UPCLOUD_TOKENS_URL, "https://hub.upcloud.com/account/api-tokens");
assert.match(p.UPCLOUD_ADVICE, /expiry/);
assert.match(p.UPCLOUD_ADVICE, /allowed IP range/);
assert.match(p.UPCLOUD_ADVICE, /only GET/);

// AWS: the steps of the setup follow its state.
assert.equal(p.setupPhase(null), "pick");
assert.equal(p.setupPhase({ start: null }), "pick");
assert.equal(p.setupPhase({ start: { stop: "This profile asks for an MFA code" } }), "pick");
assert.equal(p.setupPhase({ start: { account_id: "1" } }), "create");
assert.equal(p.setupPhase({ start: { account_id: "1" }, stack: { state: "creating" } }), "create");
assert.equal(p.setupPhase({ start: { account_id: "1" }, stack: { state: "failed" } }), "create");
assert.equal(p.setupPhase({ start: { account_id: "1" }, stack: { state: "complete", profile: { lines: "x" } } }), "profile");
assert.equal(p.setupPhase({ start: { account_id: "1" }, stack: { state: "complete", profile: { lines: "x" } }, done: "AWS 1" }), "done");
assert.equal(p.stackLine(null, false), null);
assert.deepEqual(p.stackLine(null, true), { cls: "info", text: "Waiting for the stack…" });
assert.deepEqual(p.stackLine({ state: "waiting", message: "No stack yet." }, true), { cls: "info", text: "Waiting for the stack… No stack yet." });
assert.deepEqual(p.stackLine({ state: "waiting", message: "No stack yet." }, false), { cls: "info", text: "No stack yet." });
assert.deepEqual(p.stackLine({ state: "creating", message: "Creating the stack… (CREATE_IN_PROGRESS)" }, true), { cls: "info", text: "Creating the stack… (CREATE_IN_PROGRESS)" });
assert.equal(p.stackLine({ state: "complete", message: "The stack is complete." }, false).cls, "ok");
assert.deepEqual(p.stackLine({ state: "failed", message: "The stack did not complete (ROLLBACK_COMPLETE)." }, false), { cls: "err", text: "The stack did not complete (ROLLBACK_COMPLETE)." });
// The lines are those internal/awssetup writes (Profile.Lines).
assert.equal(p.profilePreview("123456789012", "admin", "eu-central-1", "arn:aws:iam::123456789012:role/R"),
  "[profile costmap-123456789012]\nrole_arn = arn:aws:iam::123456789012:role/R\nsource_profile = admin\nregion = eu-central-1\n");

// The planned providers are named, never offered as a way to connect.
assert.deepEqual(p.COMING_SOON, ["Microsoft Azure", "Hetzner", "Scaleway", "OVHcloud", "DigitalOcean"]);

// Google Cloud: a real choice now, with its own route, words and request body.
assert.equal(p.COMING_SOON.indexOf("Google Cloud"), -1);
assert.equal(p.parseRoute("#/add/gcp").page, "add");
assert.equal(p.parseRoute("#/add/gcp").provider, "gcp");
assert.equal(p.parseRoute("#/add/azure").provider, "");
assert.equal(p.providerLabel("gcp"), "Google Cloud");
assert.equal(p.providerBadge("gcp"), "GCP");
assert.equal(p.providerBadge("aws"), "AWS");
assert.equal(p.providerBadge("upcloud"), "UC");
assert.equal(p.GCP_ADC_CMD, "gcloud auth application-default login");
assert.match(p.GCP_PERMS_URL, /^https:\/\/github\.com\/moveinfra\/costmap\/blob\/main\/docs\/gcp-permissions\.json$/);
assert.match(p.GCP_ROLES, /roles\/viewer/);
assert.match(p.GCP_ROLES, /roles\/cloudsql\.viewer/);
assert.match(p.GCP_ROLES, /roles\/serviceusage\.serviceUsageConsumer/);
assert.ok(p.EU_COMPARED.gcp && p.EU_COMPARED.aws && !p.EU_COMPARED.upcloud);
assert.deepEqual(p.gcpRequest({ project: " example-project-123456 " }), { body: { provider: "gcp", gcp_project: "example-project-123456" }, problem: "" });
assert.deepEqual(p.gcpRequest({ project: "example-project-123456", key: " /keys/sa.json ", quota: "example-quota-123456", name: " prod ", withName: true }),
  { body: { provider: "gcp", gcp_project: "example-project-123456", gcp_credentials: "/keys/sa.json", gcp_quota_project: "example-quota-123456", name: "prod" }, problem: "" });
assert.equal(p.gcpRequest({ project: "example-project-123456", withName: true }).body.name, "example-project-123456");
assert.equal(p.gcpRequest({ project: "example.com:example-project" }).problem, "");
assert.equal(p.gcpRequest({}).problem, "Enter the project id first.");
assert.match(p.gcpRequest({ project: "Bad_Project" }).problem, /6 to 30 lowercase/);
assert.match(p.gcpRequest({ project: "abc" }).problem, /6 to 30 lowercase/);
assert.match(p.gcpRequest({ project: "example-project-123456", quota: "X" }).problem, /quota project/);
assert.match(p.gcpRequest({ project: "example-project-123456", key: "sa.json" }).problem, /full path/);
assert.equal(p.gcpRequest({ project: "example-project-123456", key: "C:\\keys\\sa.json" }).problem, "");
assert.equal(p.gcpRequest({ project: "example-project-123456" }).body.gcp_credentials, undefined);

// One number per summary: whole units, "≈" when converted, "<€1" for less than one unit that is not zero.
const whole = [
  [{ micro: 2503490000, currency: "EUR" }, "€2,503"], [{ micro: 2503500000, currency: "USD" }, "$2,504"],
  [{ micro: 2503490000, currency: "EUR", converted: true }, "≈ €2,503"], [{ micro: 400000, currency: "EUR", converted: true }, "<€1"],
  [{ micro: 0, currency: "EUR" }, "€0"], [{ micro: 8100000, currency: "CHF" }, "8 CHF"], [null, "—"],
];
for (const [m, want] of whole) assert.equal(p.fmtWhole(m), want, `fmtWhole(${JSON.stringify(m)})`);
const eurT = { micro: 2503000000, currency: "EUR", converted: true };
assert.deepEqual(p.summaryTotal([{ micro: 1, currency: "USD" }], eurT), { micro: 1, currency: "USD" }, "one total: that total");
assert.deepEqual(p.summaryTotal([{ micro: 8100000, currency: "EUR" }, { micro: 2903030000, currency: "USD" }], { micro: 2503000000, currency: "EUR" }),
  { micro: 2503000000, currency: "EUR", converted: true }, "several currencies: the total in EUR, marked as converted");
assert.equal(p.summaryTotal([{ micro: 1, currency: "EUR" }, { micro: 1, currency: "USD" }], null), null, "no EUR total yet: no single number");
assert.equal(p.summaryDetail([{ micro: 8100000, currency: "EUR" }, { micro: 2903030000, currency: "USD" }], [{ micro: 25000000, currency: "USD" }], true),
  "at least €8.10 + $2,903.03 per month, + up to $25.00 upper bound, not in the total");

// The comparison with the EU clouds: what the server sent, never added up here.
const M = (micro, currency, converted) => ({ micro, currency: currency || "EUR", converted: !!converted });
const cmp = {
  currency: "EUR", aws: M(2649470000), aws_compared: M(2379960000), share: 0.898, resources: 64, compared: 41, at_least: true,
  providers: [
    { id: "upcloud", name: "UpCloud", location: "Frankfurt", low: M(1647010000), high: M(1767010000), diff_pct_low: -30.8, diff_pct_high: -25.8 },
    { id: "hetzner", name: "Hetzner", location: "Falkenstein", low: M(968990000), high: M(968990000), diff_pct_low: -59.3, diff_pct_high: -59.3 },
  ],
  call: { url: "https://moveinfra.eu/?ref=costmap#call", text: "Book a free call about the move", sub: "opens moveinfra.eu", offer: "Get CostMap Pro free for one month after the call." },
};
const cv = p.compareView(cmp);
assert.equal(cv.rows.length, 3);
assert.equal(cv.rows[0].label, "AWS");
assert.equal(cv.max, 2379960000);
assert.equal(cv.rows[1].pct, "−31% to −26%");
assert.equal(cv.rows[2].pct, "−59%");
assert.equal(cv.coverage, "Compared 41 of 64 AWS resources, 90% of the AWS run rate of at least €2,649.47 per month.");
assert.equal(p.compareView(null).empty, true);
assert.equal(p.compareView({ aws: M(1), providers: [] }).empty, true, "nothing compared: no bars");
assert.equal(p.rangeText(M(1647010000), M(1767010000)), "€1,647.01–€1,767.01");
assert.equal(p.rangeText(M(1647010000), M(1767010000), true), "€1,647–€1,767");
assert.equal(p.rangeText(M(968990000, "USD", true), M(968990000, "USD", true)), "≈ $968.99");
assert.equal(p.rangeText(M(1e9, "USD", true), M(2e9, "USD", true)), "≈ $1,000.00–$2,000.00", "one ≈ for a range");
assert.equal(p.rangeText(null, null), "—");
assert.equal(p.pctWords(4.4, 4.4), "+4%");
assert.equal(p.pctWords(0.2, 0.2), "±0%");
assert.equal(p.pctWords(undefined, undefined), "");
const cells = p.compareCells(cmp, { cells: [{ provider: "hetzner", low: M(5), high: M(5), match: "CX23" }, { provider: "upcloud", low: M(9), high: M(12), match: "DEV" }] });
assert.equal(cells.cells[0].provider.id, "upcloud", "cells follow the order of the providers");
assert.equal(cells.cells[0].cell.match, "DEV");
assert.equal(cells.best, 1, "the lowest is marked");
assert.equal(p.compareCells(cmp, { cells: [{ provider: "hetzner", high: M(5) }, { provider: "upcloud", high: M(5) }] }).best, -1, "a tie marks none");
assert.equal(p.CALL_URL, "https://moveinfra.eu/?ref=costmap#call");
assert.equal(p.CALL_OFFER, "Get CostMap Pro free for one month after the call.");
// Messages with the console page of an API: the address becomes a link; other addresses stay text.
assert.deepEqual(p.textLinks("Enable the Cloud Billing API in project p-123456. https://console.cloud.google.com/apis/library/cloudbilling.googleapis.com?project=p-123456"),
  [{ text: "Enable the Cloud Billing API in project p-123456. " }, { url: "https://console.cloud.google.com/apis/library/cloudbilling.googleapis.com?project=p-123456" }]);
assert.deepEqual(p.textLinks("see https://console.cloud.google.com/apis/library/x.googleapis.com?project=p-1. Then scan."),
  [{ text: "see " }, { url: "https://console.cloud.google.com/apis/library/x.googleapis.com?project=p-1" }, { text: ". Then scan." }]);
assert.deepEqual(p.textLinks("https://evil.example.com/apis/library/x and https://console.cloud.google.com/iam-admin"),
  [{ text: "https://evil.example.com/apis/library/x and https://console.cloud.google.com/iam-admin" }]);
assert.deepEqual(p.textLinks(""), [{ text: "" }]);

// The resource: Prices also when only the comparison with the EU clouds has something; it replaces the basket rows.
const euRow = { compared: M(9520000), what: "100 GB gp3", cheapest: 0, cells: [{ provider: "hetzner", name: "Hetzner", plan: "Volumes", location: "Falkenstein", low: M(4400000), high: M(4400000), match: "Volumes, 100 GB", diff_low: M(-5120000), diff_pct_low: -53.8 }] };
assert.equal(p.euRowOf({ eu_compare: { reason: "No equivalent" } }), null);
assert.equal(p.euRowOf({ eu_compare: euRow }), euRow);
assert.deepEqual(p.tabsFor({ resource: {}, eu_compare: euRow }, false), ["cost", "time", "prices", "ai"]);
assert.deepEqual(p.tabsFor({ resource: {}, eu_compare: { reason: "Public IPv4 address: the index has no price for it" } }, false), ["cost", "time", "ai"]);
const withBasket = { currency: "USD", eu_compare: euRow, alternatives: [
  { label: "m5.large", group: "region", current: true, shown: M(1e6, "USD") }, { label: "Hetzner CCX13", type: "CCX13", group: "eu-cloud", shown: M(2e6, "USD") }] };
const pvb = p.pricesView(withBasket);
assert.equal(pvb.compare, euRow);
assert.deepEqual(pvb.groups.map((g) => g.key), ["region", "eu"], "the nearest basket rows give way to the comparison, in the same table");
const euRows = pvb.groups[1].rows;
assert.equal(euRows[0].label, "Hetzner Volumes");
// Without options near the resource, the compared AWS amount is the "now" row.
const pvd = p.pricesView({ currency: "USD", resource: { type: "gp3", region: "eu-central-1" }, eu_compare: euRow });
assert.deepEqual(pvd.groups.map((g) => g.key), ["now", "eu"]);
assert.equal(pvd.current.shown, euRow.compared);
const rangeAlt = { diff: M(-1e6), diff_high: M(1e6), diff_pct: -10, diff_pct_high: 10 };
assert.equal(p.diffText(rangeAlt), "−10% to +10%", "a range differs as a range");
assert.equal(p.pricesView({ alternatives: withBasket.alternatives }).groups.length, 2);

// The static demo reads the comparison from its own file.
assert.equal(p.staticFile("/api/compare?currency=EUR", {}), "data/compare.EUR.json");
assert.equal(p.staticFile("/api/compare?currency=GBP", {}), "");
assert.equal(p.parseRoute("#/compare").page, "compare");
assert.equal(p.href("compare"), "#/compare");

// The green "from ... on EU clouds": the cheapest provider of a resource, or of a comparison with its coverage.
const ef = p.euFromOf(euRow);
assert.equal(ef.from, euRow.cells[0].low);
assert.equal(ef.best.name, "Hetzner");
assert.equal(ef.coverage, "");
const efAll = p.euFromOf(Object.assign({ cheapest: 1 }, cmp));
assert.equal(efAll.best.name, "Hetzner");
assert.equal(efAll.from.micro, 968990000);
assert.equal(efAll.coverage, "for 90% of the cost");
assert.equal(p.euFromOf({ reason: "x" }), null);
assert.equal(p.euFromOf({ aws_compared: M(1), providers: [], cheapest: -1 }), null);
assert.equal(p.staticFile("/api/compare?account=demo-aws&currency=USD", { accounts: { "demo-aws": "0123456789abcdef" } }), "data/compare-account/0123456789abcdef.USD.json");
assert.equal(p.staticFile("/api/compare?account=nope&currency=USD", { accounts: {} }), "");

// An UpCloud resource: the other EU clouds as plain rows, UpCloud's index price as a reference row; nothing green.
const oth = { compared: M(8100000), what: "1xCPU-1GB: 1 vCPU, 1 GiB", type: "1xCPU-1GB", cheapest: -1,
  cells: [{ provider: "hetzner", name: "Hetzner", plan: "CCX13", location: "Falkenstein", low: M(12490000), high: M(12490000), diff_low: M(4390000), diff_pct_low: 54.2 }],
  reference: { provider: "upcloud", name: "UpCloud", plan: "1xCPU-1GB", location: "Frankfurt", low: M(8300000), high: M(8300000), diff_low: M(200000), diff_pct_low: 2.5 } };
assert.equal(p.euOthersOf({ eu_others: oth }), oth);
assert.equal(p.euOthersOf({ eu_others: { compared: M(1), cells: [] } }), null);
assert.deepEqual(p.othersOptions(oth).map((o) => o.label), ["UpCloud 1xCPU-1GB", "Hetzner CCX13"]);
const upd = { currency: "EUR", resource: { provider: "upcloud", type: "1xCPU-1GB" }, eu_others: oth,
  alternatives: [{ label: "1xCPU-1GB", group: "region", current: true, shown: M(8100000) }, { label: "Hetzner CCX13", type: "CCX13", group: "eu-cloud", shown: M(12490000) }] };
const pvu = p.pricesView(upd);
assert.deepEqual(pvu.groups.map((g) => g.key), ["region", "others"], "the basket rows give way to the plain group");
assert.equal(pvu.compare, null);
assert.deepEqual(p.tabsFor({ resource: {}, eu_others: oth }, false), ["cost", "time", "prices", "ai"]);
assert.equal(p.euFromOf(p.euRowOf(upd)), null, "no green line for an UpCloud resource");
assert.deepEqual(p.pricesView({ currency: "EUR", resource: { type: "maxiops" }, eu_others: oth }).groups.map((g) => g.key), ["now", "others"]);
