/* CostMap local page. Plain JavaScript, no framework, no build step, no request to any host but the local server.
   Everything that comes from the API is put into the page with textContent, never as HTML. Charts are SVG elements
   made with the DOM API. Go computes every total; this file only formats, filters and sorts what the server sent.

   The layout: a rail with one badge per account (far left), the navigation of the selected account (its pages and
   its resource kinds by category), and the page itself with a breadcrumb and the header tools. */
(function () {
  "use strict";

  /* ------------------------------------------------------------------ pure helpers (also used by the tests) */

  var SYMBOL = { USD: "$", EUR: "€" };
  var BASIS_WORD = { list: "list price", usage: "measured", included: "included", free: "free", none: "not priced", mixed: "mixed" };
  // A no-break space: between "≈" and its amount, and between an amount and a currency code, so that a line never
  // breaks inside an amount.
  var NB = " ";
  var MONTHS = ["January", "February", "March", "April", "May", "June", "July", "August", "September", "October", "November", "December"];

  function groupThousands(digits) {
    return digits.replace(/\B(?=(\d{3})+(?!\d))/g, ",");
  }

  // fmtMicro formats integer micro-units with two decimals and thousands separators. Amounts between zero and half
  // a cent show as "<$0.01" so that a small amount is never shown as zero.
  function fmtMicro(micro, currency) {
    if (typeof micro !== "number" || !isFinite(micro)) return "—";
    var neg = micro < 0;
    var abs = Math.abs(micro);
    var sym = SYMBOL[currency];
    var wrap = function (text) {
      if (sym) return sym + text;
      return currency ? text + NB + currency : text;
    };
    if (abs > 0 && abs < 5000) return (neg ? "-<" : "<") + wrap("0.01");
    var cents = Math.round(abs / 10000);
    var frac = cents % 100;
    var text = wrap(groupThousands(String(Math.floor(cents / 100))) + "." + (frac < 10 ? "0" : "") + frac);
    return (neg && cents > 0 ? "-" : "") + text;
  }

  // approx says whether an amount carries "≈": a conversion went into it, it is not zero (a zero is the same zero
  // in every currency) and it is not shown as "<0.01" ("less than a cent" holds at any rate, and "≈<" would say
  // two things about one number). The terminal has the same rule (internal/render).
  function approx(money) {
    return !!money && !!money.converted && money.micro !== 0 && Math.abs(money.micro) >= 5000;
  }

  // fmtMoney formats a view.Money: a dash for "not priced", "≈" for converted amounts, parentheses for reference rows.
  function fmtMoney(money, opt) {
    var ref = opt && opt.ref;
    if (!money || typeof money.micro !== "number") return ref ? "(—)" : "—";
    var text = fmtMicro(money.micro, money.currency);
    if (approx(money)) text = "≈" + NB + text;
    return ref ? "(" + text + ")" : text;
  }

  // totalParts gives the amounts of the header for one of "monthly", "up_to", "billed" and "saving": the single
  // total, or one per currency when each account is shown in its own currency and they do not share one
  // (totals.by_currency). Amounts in different currencies are shown side by side, never added.
  function totalParts(t, key) {
    if (!t) return [];
    if (t.by_currency && t.by_currency.length) return t.by_currency.map(function (c) { return c[key]; }).filter(Boolean);
    return t[key] ? [t[key]] : [];
  }

  // fmtMoneyList prints such amounts: "$2,903.03 + €163.55". With lead, every amount is introduced by it.
  function fmtMoneyList(parts, lead) {
    return (parts || []).map(function (m) { return (lead || "") + fmtMoney(m); }).join(" + ");
  }

  // inTotals says whether amounts in a currency are part of the totals of the tree.
  function inTotals(tree, currency) {
    var by = tree && tree.totals && tree.totals.by_currency;
    if (by && by.length) return by.some(function (c) { return c.currency === currency; });
    return !!tree && currency === tree.currency;
  }

  // mixedCurrencies says whether the tree has one total per currency instead of a single one.
  function mixedCurrencies(tree) {
    return !!(tree && tree.totals && tree.totals.by_currency && tree.totals.by_currency.length);
  }

  function fmtNumber(v, maxDecimals) {
    if (typeof v !== "number" || !isFinite(v)) return "—";
    var d = maxDecimals == null ? 2 : maxDecimals;
    var s = Math.abs(v).toFixed(d);
    if (s.indexOf(".") >= 0) s = s.replace(/0+$/, "").replace(/\.$/, "");
    var parts = s.split(".");
    var out = groupThousands(parts[0]) + (parts[1] ? "." + parts[1] : "");
    return v < 0 && out !== "0" ? "-" + out : out;
  }

  // fmtUnitPrice keeps the digits of a unit price (for example $0.0000133334) and shows at least two decimals.
  function fmtUnitPrice(v, currency) {
    if (typeof v !== "number" || !isFinite(v)) return "—";
    var s = Math.abs(v).toFixed(10).replace(/0+$/, "");
    var parts = s.split(".");
    var frac = parts[1] || "";
    while (frac.length < 2) frac += "0";
    var text = groupThousands(parts[0]) + "." + frac;
    var sym = SYMBOL[currency];
    text = sym ? sym + text : currency ? text + NB + currency : text;
    return v < 0 ? "-" + text : text;
  }

  function basisWord(b) {
    return BASIS_WORD[b] || b || "";
  }

  function plural(n, one, many) {
    return fmtNumber(n, 0) + " " + (n === 1 ? one : many);
  }

  // validTime parses an RFC 3339 time and treats Go's zero time and empty values as "never".
  function validTime(iso) {
    if (!iso || typeof iso !== "string") return null;
    var t = Date.parse(iso);
    if (isNaN(t) || t < Date.UTC(2000, 0, 1)) return null;
    return t;
  }

  function fmtAgo(iso, nowMs) {
    var t = validTime(iso);
    if (t === null) return "";
    var s = Math.max(0, Math.floor((nowMs - t) / 1000));
    if (s < 60) return "just now";
    if (s < 3600) return Math.floor(s / 60) + " min ago";
    if (s < 172800) return Math.floor(s / 3600) + " h ago";
    return Math.floor(s / 86400) + " days ago";
  }

  function fmtDate(iso) {
    var t = validTime(iso);
    return t === null ? "" : new Date(t).toISOString().slice(0, 10);
  }

  function fmtDateTime(iso) {
    var t = validTime(iso);
    return t === null ? "" : new Date(t).toISOString().slice(0, 16).replace("T", " ") + " UTC";
  }

  // periodName turns "2026-11" into "November" (with the year when it is not the current one).
  function periodName(period, nowMs) {
    var m = /^(\d{4})-(\d{2})$/.exec(period || "");
    if (!m || +m[2] < 1 || +m[2] > 12) return period || "";
    var name = MONTHS[+m[2] - 1];
    return new Date(nowMs).getUTCFullYear() === +m[1] ? name : name + " " + m[1];
  }

  // refAmount is the amount of a reference row, in parentheses because it is in no sum. A resource that has only
  // an upper bound shows "up to X", never the dash of "not priced".
  function refAmount(monthly, upTo) {
    if (monthly && upTo) return "(" + fmtMoney(monthly) + " + up to " + fmtMoney(upTo) + ")";
    if (upTo) return "(up to " + fmtMoney(upTo) + ")";
    return fmtMoney(monthly, { ref: true });
  }

  // amountParts gives the text of the "Per month" cell: the amount, what comes before it and what is added to it.
  function amountParts(n, m) {
    var out = { pre: "", main: "", extras: [] };
    if (n.kind === "ref") { out.main = refAmount(m.monthly, m.upTo); return out; }
    if (n.kind === "notscanned" || n.kind === "unseen") return out;
    if (n.kind === "line") {
      if (m.monthly) out.main = fmtMoney(m.monthly);
      else if (m.upTo) out.main = "up to " + fmtMoney(m.upTo);
      else out.main = "—";
      return out;
    }
    // Nothing but an upper bound: it is the amount of the row, as in the terminal, without the dash of "not
    // priced" in front. A row with something that is not priced keeps the dash and has the bound beside it.
    if (!m.monthly && m.upTo && !(m.notPriced > 0) && n.kind !== "notpriced") { out.main = "up to " + fmtMoney(m.upTo); return out; }
    if (n.at_least && m.monthly) out.pre = "at least";
    out.main = fmtMoney(m.monthly);
    if (m.notPriced > 0 && n.kind !== "notpriced") {
      if (n.kind === "resource") { if (m.monthly) out.extras.push("+ part not priced"); }
      else out.extras.push("+ " + fmtNumber(m.notPriced, 0) + " not priced");
    }
    if (m.upTo) out.extras.push((m.monthly || out.extras.length ? "+ up to " : "up to ") + fmtMoney(m.upTo));
    return out;
  }

  function splitScope(scope) {
    var s = String(scope || "");
    var i = s.indexOf(" / ");
    return i < 0 ? { region: s || "account", service: "" } : { region: s.slice(0, i), service: s.slice(i + 3) };
  }

  function isFinal(status) {
    return status === "done" || status === "skipped" || status === "denied" || status === "failed";
  }

  // requestOptions is what the page hands to fetch. The server accepts a POST, PUT or DELETE only with
  // Content-Type application/json (part of its cross-site protection), also when the request has no body.
  function requestOptions(method, body) {
    var opt = { method: method, headers: { Accept: "application/json" }, credentials: "same-origin", cache: "no-store" };
    if (method !== "GET" && method !== "HEAD") opt.headers["Content-Type"] = "application/json";
    if (body !== undefined) opt.body = JSON.stringify(body);
    return opt;
  }

  // The server reports a cancelled account as failed with this message (or with the status "cancelled").
  function isCancelled(a) {
    return !!a && (a.status === "cancelled" || (a.status === "failed" && a.message === "Scan cancelled."));
  }

  // scanOutcome is the sentence shown when a run is over. A cancelled run saves nothing for the accounts that had
  // not finished, so it must not be described as a finished scan with gaps.
  function scanOutcome(sc) {
    var accts = sc.order.map(function (id) { return sc.accounts[id]; });
    if (accts.some(isCancelled)) return { kind: "cancelled", text: "Scan cancelled. Accounts that had not finished keep their previous scan." };
    var gaps = accts.some(function (a) {
      return a.gaps > 0 || a.status === "failed" || a.order.some(function (r) {
        return a.regions[r].order.some(function (s) { var st = a.regions[r].steps[s].status; return st === "denied" || st === "failed"; });
      });
    });
    if (gaps) return { kind: "gaps", text: "Scan finished with gaps. What could not be read is not in the totals." };
    return { kind: "ok", text: "Scan finished." };
  }

  // scanStepsLine is the line under the progress bar. Step counts also cover price lists, plans and usage rows,
  // so they are never called resources; the number of resources comes from the account event. seen is the number
  // of steps reported so far; known is the provider's own total when it stated one up front, else 0. While a scan
  // runs without a known total the line counts what is done and names no total: the steps seen so far are not the
  // steps there will be.
  function scanStepsLine(finished, seen, items, status, cancelled, known) {
    if (!seen && !status) return "Waiting to start.";
    if (cancelled) return plural(finished, "step", "steps") + " finished before the scan was cancelled";
    if (status) return plural(finished, "step", "steps") + " done";
    var text = known > 0 ? finished + " of " + known + " " + (known === 1 ? "step" : "steps") : plural(finished, "step", "steps") + " done";
    return text + " · " + plural(items, "item", "items") + " read so far";
  }

  // scanBar says how the progress bar of an account is drawn: "done" (full) when its scan ended well, "none" when
  // it failed or was cancelled, "known" with a share while it runs and the provider stated its total up front,
  // "unknown" (an indeterminate bar) while it runs and the total is still growing, and "waiting" (an empty bar)
  // while no step of it has been reported yet. seen is the number of steps reported so far.
  function scanBar(finished, status, cancelled, known, seen) {
    if (cancelled || status === "failed" || status === "cancelled") return { mode: "none" };
    if (status) return { mode: "done" };
    if (known > 0) return { mode: "known", now: Math.min(finished, known), max: known };
    return seen > 0 ? { mode: "unknown" } : { mode: "waiting" };
  }

  // stepsFinal says whether every step of an account is known: its scan is over, or the provider stated the number
  // of its steps up front and as many have been reported. Until then a region can still get more services, and
  // "13 of 14 services" would count against a total that is still growing.
  function stepsFinal(status, known, seen) {
    return !!status || (known > 0 && seen >= known);
  }

  // regionLine words the progress of one region: "3 of 7 services" once 7 is final (stepsFinal), and until then
  // what is done, without a total.
  function regionLine(name, done, seen, final) {
    if (final) return name + ": " + done + " of " + seen + " " + (seen === 1 ? "service" : "services");
    return name + ": " + plural(done, "service", "services") + " done";
  }

  // controlName turns the label of a form control into its name ("Sort by" -> "sort-by"): every control the page
  // creates has a name or an id, as browsers ask for autofill and for a form's own bookkeeping.
  function controlName(label) {
    return String(label || "field").toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-+|-+$/g, "") || "field";
  }

  // accountState is the text next to the account name on the Scan screen.
  function accountState(a) {
    if (isCancelled(a)) return "cancelled";
    if (a.status === "done") return "done: " + plural(a.resources, "resource", "resources") + (a.gaps ? ", " + plural(a.gaps, "gap", "gaps") : "");
    if (a.status === "failed") return "failed";
    return a.order && a.order.length ? "scanning" : "queued";
  }

  // accountFacts lists what the Accounts screen says about one account of GET /api/state. With fixed (the static
  // demo, whose scans were made up on one day and do not age) the scan is named by its date, not by how long ago
  // it was.
  function accountFacts(a, nowMs, fixed) {
    var facts = [providerLabel(a.provider) + (a.cloud_id ? " " + a.cloud_id : ""), a.aws_profile ? "profile " + a.aws_profile : "", a.aws_key ? "key " + a.aws_key : "",
      a.gcp_project && a.gcp_project !== a.cloud_id ? "project " + a.gcp_project : ""];
    if (a.scanning) facts.push("scanning");
    else if (validTime(a.last_scan) !== null) facts.push((fixed ? "made-up scan of " + fmtDate(a.last_scan) : "scanned " + fmtAgo(a.last_scan, nowMs)) + ": " + plural(a.resources || 0, "resource", "resources") + (a.gaps ? ", " + plural(a.gaps, "gap", "gaps") : ""));
    else facts.push("not scanned yet");
    if (a.locked) facts.push("over the plan limit: not scanned");
    return facts.filter(Boolean);
  }

  function providerLabel(p) { return p === "aws" ? "AWS" : p === "upcloud" ? "UpCloud" : p === "gcp" ? "Google Cloud" : p === "demo" ? "Demo" : p || ""; }

  // providerBadge is the short provider word under the letters of an account's badge in the rail.
  function providerBadge(p) { return p === "upcloud" ? "UC" : p === "aws" ? "AWS" : p === "gcp" ? "GCP" : providerLabel(p); }

  // ADD_PROVIDERS are the providers that have a flow under #/add/<id>.
  var ADD_PROVIDERS = ["aws", "upcloud", "gcp", "demo"];

  // secretPlace names where an UpCloud token is stored, from secret_backend of GET /api/state.
  function secretPlace(backend) {
    if (backend === "keyring") return "the keychain of this computer";
    if (backend === "file") return "a secrets file in the CostMap data folder (readable only by you)";
    return "the secret store of this computer";
  }

  // usageView gives the Utilisation section its window sentences and rows. CPU (and the provider's extra metrics)
  // cover usage.days; network traffic can cover another number of days, which arrives as extra.net_days.
  function usageView(u) {
    var num = function (v) { return typeof v === "number" && isFinite(v); };
    var pct = function (v) { return num(v) ? fmtNumber(v, 1) + "%" : null; };
    var gb = function (v) { return num(v) ? fmtNumber(v, 1) + " GB" : null; };
    var extra = u.extra || {};
    var days = num(u.days) && u.days > 0 ? u.days : 0;
    var netDays = num(extra.net_days) && extra.net_days > 0 ? extra.net_days : days;
    var hasNet = num(u.net_out_gb) || num(u.net_in_gb);
    var pairs = [["CPU average", pct(u.cpu_avg)], ["CPU maximum", pct(u.cpu_max)], ["CPU 99.5th percentile of hourly maxima", pct(u.cpu_p99)], ["Network out", gb(u.net_out_gb)], ["Network in", gb(u.net_in_gb)]];
    var others = 0;
    Object.keys(extra).sort().forEach(function (k) {
      if (k === "net_days") return;
      others++;
      pairs.push([k.replace(/_/g, " "), fmtNumber(extra[k], 2)]);
    });
    var hasOther = num(u.cpu_avg) || num(u.cpu_max) || num(u.cpu_p99) || others > 0;
    var windows = [];
    if (hasNet && !hasOther) {
      if (netDays) windows.push("Network in and out: measured over " + plural(netDays, "day", "days") + ".");
    } else {
      if (days) windows.push("Measured over " + plural(days, "day", "days") + ".");
      if (hasNet && netDays && netDays !== days) windows.push("Network in and out: measured over " + plural(netDays, "day", "days") + ".");
    }
    return { windows: windows, pairs: pairs };
  }

  // displayCurrency is the currency the page shows: "currency" of GET /api/state, which is the saved setting or,
  // without one, the currency all scanned accounts share, else EUR. The command line uses the same rule.
  // "native" means each account in its own currency; it is the third choice of the currency switch.
  function displayCurrency(st) {
    var c = st && typeof st.currency === "string" ? st.currency.toUpperCase() : "";
    if (!c) c = st && st.settings && typeof st.settings.currency === "string" ? st.settings.currency.toUpperCase() : "";
    if (c === "NATIVE") return "native";
    return /^[A-Z]{3}$/.test(c) ? c : "EUR";
  }

  // currencyParam is the value of ?currency= for a display currency. The server takes EUR, USD or native; a
  // currency that all accounts share and that is neither EUR nor USD is their native one.
  function currencyParam(c) { return c === "EUR" || c === "USD" ? c : "native"; }

  // currencyWords names a choice of the currency switch in a sentence.
  function currencyWords(c) { return c === "native" ? "the currency of each account" : c; }

  // billedScope names the accounts the billed amount comes from when that is not every account of the tree, and
  // says what holds for the others, as the terminal does. Both are empty when every account is in the amount.
  function billedScope(tree) {
    var withBilled = [], rest = 0, restBilled = false;
    ((tree && tree.accounts) || []).forEach(function (a) {
      if (a.billed && inTotals(tree, a.billed.currency)) withBilled.push(a.label || "");
      else { rest++; if (a.billed) restBilled = true; }
    });
    if (!withBilled.length || !rest) return { only: "", others: "" };
    var only = withBilled.length > 1 ? withBilled.slice(0, -1).join(", ") + " and " + withBilled[withBilled.length - 1] : withBilled[0];
    var others = restBilled ? (rest === 1 ? "the other account is not in this amount" : "the other accounts are not in this amount")
      : (rest === 1 ? "no billed amount is read for the other account" : "no billed amount is read for the other accounts");
    return { only: only, others: others };
  }

  // gapBadgeClass is the style of the status of a "not scanned" entry: plain for entries that are not failures
  // (left out on purpose, not offered in the region, information beside the estimate), red otherwise.
  function gapBadgeClass(status) {
    return status === "skipped" || status === "unavailable" || status === "info" ? "plain" : "bad";
  }

  // gapWord is the word shown for the status of a "not scanned" entry.
  function gapWord(status) { return status === "info" ? "information only" : status || ""; }

  // previewSize and previewCost word the size and the cost of an advisor question before it is sent. The size is
  // estimated on this computer: counting it at the AI service would send the scan before the user agreed.
  function previewSize(p) { return "about " + fmtNumber((p && p.input_tokens) || 0, 0) + " input tokens (estimated on this computer)"; }

  function previewCost(p) {
    if (!p || typeof p.cost_usd !== "number" || !(p.cost_usd > 0)) return "not known for this model";
    return "about " + fmtUnitPrice(p.cost_usd, "USD") + " at list price, charged by the AI service";
  }

  // notPricedNotice is the warning in the detail panel: the reason of GET /api/resource, which is the provider's
  // reason or what the server derived from the cost lines. With an estimate the resource is partly not priced.
  // A resource with nothing but an upper bound (up_to without monthly, no reason) is not "not priced": the panel
  // shows "up to X" for it, as its row in the tree does.
  function notPricedNotice(d) {
    var r = (d && d.resource) || {};
    var reason = (d && d.not_priced_reason) || r.not_priced_reason || "";
    if (reason) return (d.monthly ? "Partly not priced: " : "Not priced: ") + reason;
    return d && !d.monthly && !d.up_to ? "Not priced: no price information." : "";
  }

  // upToText is the upper bound of a resource in the detail panel: "up to $2.32" when it is all the resource has,
  // "+ up to $2.03" next to an estimate. Empty without one.
  function upToText(d) {
    if (!d || !d.up_to || typeof d.up_to.micro !== "number") return "";
    return (d.monthly ? "+ up to " : "up to ") + fmtMoney(d.up_to);
  }

  // lineQuantity is the quantity of a cost line with its unit, as the detail panel writes it. unit is the unit as
  // GET /api/resource gives it for this quantity (line_units: "Availability Zones" for 2), else that of the line.
  function lineQuantity(l, unit) {
    var u = typeof unit === "string" ? unit : l.unit;
    return fmtNumber(l.quantity, 4) + (u ? " " + u : "");
  }

  // attachedToList gives the "Attached to" section its entries: the names GET /api/resource sends (attached_to:
  // label, type and the id to open), so that the panel reads the same whether it was opened from a row or from a
  // link, with or without a tree. An entry without a resource is an id that is in no scan: text, not a link.
  // An answer without the names (an older server) falls back to the ids.
  function attachedToList(d) {
    var r = (d && d.resource) || {};
    if (d && d.attached_to && d.attached_to.length) {
      return d.attached_to.map(function (a) { return { label: a.label || a.resource || "", type: a.type || "", resource: a.resource || "" }; });
    }
    return (r.attached_to || []).map(function (id) { return { label: id, type: "", resource: id }; });
  }

  // lineAmount is the amount of a cost line in the detail panel: in the currency of the line, which is that of
  // its account, and next to it in the currency the page shows (shown, a Money of GET /api/resource) when that is
  // another one: "$335.80 (≈ €309.49)".
  function lineAmount(l, shown) {
    if (l.basis === "none") return "—";
    var text = fmtMicro(l.amount_micro, l.currency);
    if (shown && shown.currency && shown.currency !== l.currency) text += " (" + fmtMoney(shown) + ")";
    return (l.upper_bound ? "up to " : "") + text;
  }

  // savingText words the possible saving of a finding. saving is its amount in the currency the page shows, as
  // the Findings tab has it; without one the finding's own amount is used.
  function savingText(f, saving) {
    var m = saving || (f.saving_micro > 0 ? { micro: f.saving_micro, currency: f.currency } : null);
    if (!m || !(m.micro > 0)) return "";
    return "Possible saving: up to " + fmtMoney(m) + " per month" + (f.saving_kind === "upper" ? " (an upper bound, not in the saving total)" : f.saving_kind === "estimate" ? " (estimated from list prices)" : "");
  }

  // currencyHint is the sentence of the detail panel about currencies. It is shown whenever the account of the
  // resource is in another currency than the one the page shows, whatever the amounts are.
  function currencyHint(d) {
    if (!d || !d.currency || !d.account_currency || d.currency === d.account_currency) return "";
    return "Shown in " + d.currency + ": amounts with “≈” are converted from " + d.account_currency + ", the currency of the account, at the ECB reference rate. " +
      "Each cost line shows its amount in " + d.account_currency + " first.";
  }
  // The two sentences the server sends with a 401 (NotSignedIn and SessionLost in internal/server), word for word.
  var NOT_SIGNED_IN = "This browser is not signed in.";
  var SESSION_LOST = "The link CostMap printed works once: open it if it has not been used yet, otherwise stop CostMap (Ctrl+C) and start CostMap again to get a new link.";

  // The one line the Accounts screen shows instead of the connect forms in "costmap demo".
  var DEMO_NOTE = "The demo cannot connect real accounts. Run costmap without demo to connect one.";

  // What the summary, the findings and the terminal say with the same words (ScopeNote, NotCoveredPrefix and
  // SavingTotalNote in internal/view).
  var SCOPE_NOTE = "List prices for what runs now, plus measured usage of the last 30 days. Before discounts, credits and taxes. Not an invoice.";
  var NOT_COVERED_PREFIX = "No estimate covers ";
  var SAVING_TOTAL_NOTE = "one finding per resource; savings that are only an upper bound are not included";
  // UPPER_NOTE says what an upper bound is, in the words of the cost lines and of the summary.
  var UPPER_NOTE = "upper bound, not in the total";
  /* ------------------------------------------------------------------ routes, navigation and reports (pure) */

  // parseRoute reads the hash of the page. Every page has its own address, so a reload keeps the place:
  //   #/                      overview of all accounts       #/a/ID                overview of one account
  //   #/list?kind=&cat=&zone= resources of all accounts      #/a/ID/list?kind=...  resources of one account
  //   #/findings #/notpriced #/notscanned                    #/a/ID/findings, /notpriced, /notscanned, /unseen, /scan
  //   #/r/RESOURCE-ID         one resource                   #/add, #/add/aws, #/add/upcloud, #/add/demo
  //   #/scan #/advisor #/settings #/compare (the AWS resources on EU clouds)
  // The addresses of the earlier page (#/costs?r=ID, #/costs, #/connect) still lead to the same things.
  function parseRoute(hash) {
    var raw = String(hash || "").replace(/^#\/?/, "");
    var q = raw.indexOf("?");
    var path = q < 0 ? raw : raw.slice(0, q);
    var params = {};
    if (q >= 0) raw.slice(q + 1).split("&").forEach(function (kv) {
      if (!kv) return;
      var i = kv.indexOf("=");
      try { params[decodeURIComponent(i < 0 ? kv : kv.slice(0, i))] = i < 0 ? "" : decodeURIComponent(kv.slice(i + 1)); } catch (e) { /* a broken escape is left out */ }
    });
    var parts = path.split("/").filter(function (p) { return p !== ""; });
    var r = { page: "overview", acct: "", id: "", provider: "", params: params };
    var dec = function (s) { try { return decodeURIComponent(s); } catch (e) { return s; } };
    var subs = { list: 1, findings: 1, notpriced: 1, notscanned: 1, unseen: 1, scan: 1 };
    if (!parts.length || parts[0] === "home") {
      if (parts[1] && subs[parts[1]]) r.page = parts[1];
      return r;
    }
    switch (parts[0]) {
      case "a":
        r.acct = dec(parts[1] || "");
        if (parts[2] && subs[parts[2]]) r.page = parts[2];
        if (!r.acct) r.page = "overview";
        return r;
      case "r":
        r.page = "resource"; r.id = dec(parts.slice(1).join("/"));
        if (!r.id) r.page = "overview";
        return r;
      case "add":
        r.page = "add"; r.provider = ADD_PROVIDERS.indexOf(parts[1]) >= 0 ? parts[1] : "";
        return r;
      case "costs":
        if (params.r) { r.page = "resource"; r.id = params.r; }
        return r;
      case "connect": r.page = "add"; return r;
      case "list": case "findings": case "notpriced": case "notscanned": case "scan": case "advisor": case "settings": case "compare":
        r.page = parts[0];
        return r;
    }
    return r;
  }

  // href builds the address of a page: href("list", "aws-1", {kind: "aws.ec2.instance"}).
  function href(page, acct, params) {
    var base = page === "resource" ? "#/r/" + encodeURIComponent(acct || "")
      : page === "add" ? "#/add" + (acct ? "/" + acct : "")
      : page === "scan" && !acct ? "#/scan"
      : page === "advisor" || page === "settings" || page === "compare" ? "#/" + page
      : acct ? "#/a/" + encodeURIComponent(acct) + (page && page !== "overview" ? "/" + page : "")
      : "#/" + (page && page !== "overview" ? page : "");
    var q = Object.keys(params || {}).filter(function (k) { return params[k] !== "" && params[k] != null; })
      .map(function (k) { return encodeURIComponent(k) + "=" + encodeURIComponent(params[k]); });
    return base + (q.length ? "?" + q.join("&") : "");
  }

  // initials gives the two letters of the badge of an account: the first letters of its first two words, or the
  // first two letters of a name of one word. "Demo AWS" -> "DA", "upcloud" -> "UP".
  function initials(name) {
    var words = String(name || "").split(/[^A-Za-z0-9]+/).filter(Boolean);
    if (!words.length) return "?";
    if (words.length === 1) return words[0].slice(0, 2).toUpperCase();
    return (words[0][0] + words[1][0]).toUpperCase();
  }

  // accountHealth is the state the bar under the badge of an account shows: "scanning", "failed" (its last scan
  // in this session failed), "never" (no scan stored), "partial" (gaps, or resources that are not priced: the
  // total is a lower bound or leaves something out) or "ok".
  function accountHealth(a, node, lastStatus) {
    if (!a) return "never";
    if (a.scanning) return "scanning";
    if (lastStatus === "failed" || (a.last_error && lastStatus !== "done")) return "failed";
    if (validTime(a.last_scan) === null) return "never";
    if (a.gaps > 0 || (node && (node.not_priced > 0 || node.at_least))) return "partial";
    return "ok";
  }

  var HEALTH_WORDS = { scanning: "scanning", failed: "last scan failed", never: "not scanned yet", partial: "scanned with gaps or items that are not priced", ok: "scanned without gaps" };
  function healthWords(h) { return HEALTH_WORDS[h] || ""; }

  // accountNode finds the row of an account in the tree of GET /api/view.
  function accountNode(tree, id) {
    var list = (tree && tree.accounts) || [];
    for (var i = 0; i < list.length; i++) if (list[i].id === "a:" + id) return list[i];
    return null;
  }

  // kindKey is the kind id at the end of the id of a kind row ("a:x/c:compute/k:aws.ec2.instance").
  function kindKey(id) {
    var i = String(id || "").lastIndexOf("/k:");
    return i < 0 ? "" : id.slice(i + 3);
  }

  // categoryKey is the category word of the id of a category row ("a:x/c:compute" -> "compute").
  function categoryKey(id) {
    var m = /\/c:([^/]+)$/.exec(String(id || ""));
    return m ? m[1] : "";
  }

  // categoriesOf lists the category rows of an account row, each with its kind rows, in the order of the tree.
  // For all accounts the page uses Tree.groups, which the server sums: the page never adds amounts up.
  function categoriesOf(node) {
    return ((node && node.children) || []).filter(function (c) { return c.kind === "category"; });
  }

  // navCounts counts what the "Account" group of the navigation shows next to its items: findings (badges of
  // the resources, as the Findings page lists them), resources that are not priced, entries that were not
  // scanned and billing entries of resources that are gone.
  function navCounts(node) {
    var out = { findings: 0, notPriced: 0, notScanned: 0, unseen: 0, unseenLabel: "" };
    (function walk(list) {
      (list || []).forEach(function (c) {
        if (c.kind === "resource") out.findings += (c.badges || []).length;
        if (c.kind === "category" || c.kind === "kind" || c.kind === "notpriced") walk(c.children);
      });
    })(node && node.children);
    ((node && node.children) || []).forEach(function (c) {
      if (c.kind === "notpriced") out.notPriced += (c.children || []).length;
      if (c.kind === "notscanned") out.notScanned += (c.children || []).length;
      if (c.kind === "unseen" && c.children) { out.unseen += c.children.length; out.unseenLabel = out.unseenLabel || c.label; }
    });
    return out;
  }

  // searchText is what the search box of a list looks in.
  function searchText(n) {
    return [n.label, n.sub, n.type, n.zone, n.addr, n.state, n.resource, n.note, (n.badges || []).join(" ")]
      .filter(Boolean).join("\n").toLowerCase();
  }

  // freeRow says whether a resource row costs nothing by design and is hidden until "Show free" is ticked: as
  // in the terminal tree, a free row with a finding or an upper bound stays.
  function freeRow(n) {
    return n.basis === "free" && !n.up_to && !(n.badges && n.badges.length);
  }

  // listRows gives the rows of a resource list: the resource rows of the given kind rows (attached items are
  // not rows here; they are in the detail), filtered and sorted. Each source is {node, account, accountLabel}.
  // No amount is added up: the totals row of the page shows the sums the server sent.
  function listRows(sources, f) {
    f = f || {};
    var needle = String(f.q || "").trim().toLowerCase();
    var opts = { zones: {}, states: {}, badges: {} };
    var rows = [], hiddenFree = 0, all = 0;
    (sources || []).forEach(function (s) {
      ((s.node && s.node.children) || []).forEach(function (n) {
        if (n.kind !== "resource") return;
        all++;
        if (n.zone) opts.zones[n.zone] = true;
        if (n.state) opts.states[n.state] = true;
        (n.badges || []).forEach(function (b) { opts.badges[b] = true; });
        if (f.zone && n.zone !== f.zone) return;
        if (f.state && n.state !== f.state) return;
        if (f.finding === "*" && !(n.badges && n.badges.length)) return;
        if (f.finding && f.finding !== "*" && (n.badges || []).indexOf(f.finding) < 0) return;
        if (needle && searchText(n).indexOf(needle) < 0) return;
        if (!f.showFree && freeRow(n)) { hiddenFree++; return; }
        rows.push({ n: n, account: s.account || "", accountLabel: s.accountLabel || "", kindLabel: s.node.label || "" });
      });
    });
    sortRows(rows, f.sort || "cost", f.dir || "");
    var keys = function (o) { return Object.keys(o).sort(); };
    return { rows: rows, hiddenFree: hiddenFree, all: all, options: { zones: keys(opts.zones), states: keys(opts.states), badges: keys(opts.badges) } };
  }

  // SORT_DEFAULT is the direction a column sorts in when its header is pressed first: amounts high to low,
  // texts A to Z.
  var SORT_DEFAULT = { cost: "desc", billed: "desc", name: "asc", state: "asc", type: "asc", zone: "asc", id: "asc", addr: "asc", kind: "asc", account: "asc", findings: "desc" };

  function sortRows(rows, key, dir) {
    var d = (dir || SORT_DEFAULT[key] || "asc") === "desc" ? -1 : 1;
    var money = function (m) { return m && typeof m.micro === "number" ? m.micro : null; };
    var text = function (r) {
      switch (key) {
        case "state": return r.n.state || "";
        case "type": return r.n.type || "";
        case "zone": return r.n.zone || "";
        case "id": return r.n.sub || "";
        case "addr": return r.n.addr || "";
        case "kind": return r.kindLabel || "";
        case "account": return r.accountLabel || "";
      }
      return r.n.label || "";
    };
    var byName = function (a, b) {
      var x = (a.n.label || "").toLowerCase(), y = (b.n.label || "").toLowerCase();
      return x < y ? -1 : x > y ? 1 : a.n.id < b.n.id ? -1 : a.n.id > b.n.id ? 1 : 0;
    };
    rows.sort(function (a, b) {
      if (key === "cost" || key === "billed") {
        // Rows without an amount (not priced, nothing but an upper bound) come last in either direction, ordered
        // by their upper bound.
        var x = money(key === "cost" ? a.n.monthly : a.n.billed), y = money(key === "cost" ? b.n.monthly : b.n.billed);
        if (x === null && y === null) { var ux = money(a.n.up_to) || 0, uy = money(b.n.up_to) || 0; return ux !== uy ? (uy - ux) : byName(a, b); }
        if (x === null) return 1;
        if (y === null) return -1;
        return x !== y ? (x - y) * d : byName(a, b);
      }
      if (key === "findings") {
        var fa = (a.n.badges || []).length, fb = (b.n.badges || []).length;
        return fa !== fb ? (fa - fb) * d : byName(a, b);
      }
      var s = text(a).toLowerCase(), t = text(b).toLowerCase();
      return s !== t ? (s < t ? -d : d) : byName(a, b);
    });
    return rows;
  }

  // topBy picks the rows with the largest amounts, for the charts: at most n, rows without an amount left out,
  // and only rows in the given currency (amounts in different currencies are never ranked against each other).
  function topBy(nodes, n, currency) {
    return (nodes || []).filter(function (x) { return x && x.monthly && x.monthly.micro > 0 && (!currency || x.monthly.currency === currency); })
      .slice().sort(function (a, b) { return b.monthly.micro - a.monthly.micro || (a.label < b.label ? -1 : 1); }).slice(0, n);
  }

  // resourceRows lists the resource rows below the given category rows.
  function resourceRows(categories) {
    var out = [];
    (categories || []).forEach(function (c) {
      (c.children || []).forEach(function (k) {
        (k.children || []).forEach(function (r) { if (r.kind === "resource") out.push(r); });
      });
    });
    return out;
  }

  // compositionOf gives the bar list of a resource detail: what its estimate is made of. Its own cost lines and
  // the items attached to it, each with its amount in the currency the page shows (line_amounts and attached of
  // GET /api/resource), and the upper bounds apart from them: they are drawn hatched and are in no total. A line
  // without a price has no bar; the detail says why. total is the server's "with attached items" or, without
  // attached items, the estimate of the resource itself.
  function compositionOf(d) {
    var r = (d && d.resource) || {};
    var counted = [], bounds = [];
    (r.lines || []).forEach(function (l, i) {
      var m = (d.line_amounts || [])[i] || null;
      if (l.basis === "none" || !m) return;
      var part = { label: l.component || "Cost line", money: m, own: true, basis: l.basis, window: l.window || "" };
      if (l.upper_bound) bounds.push(part); else counted.push(part);
    });
    (d && d.attached || []).forEach(function (a) {
      var base = { label: a.label || a.resource || "", sub: a.type || "", own: false, resource: a.resource || "", home: a.ref_to || "" };
      if (a.monthly) counted.push(Object.assign({ money: a.monthly, basis: a.basis || "" }, base));
      if (a.up_to) bounds.push(Object.assign({ money: a.up_to, basis: "" }, base));
      if (!a.monthly && !a.up_to) counted.push(Object.assign({ money: null, basis: "none" }, base));
    });
    var max = 0;
    counted.concat(bounds).forEach(function (p) { if (p.money && p.money.micro > max) max = p.money.micro; });
    var hasAttached = (d && d.attached || []).length > 0;
    return { counted: counted, bounds: bounds, max: max, total: hasAttached ? (d.with_attached || d.monthly || null) : (d && d.monthly) || null, attached: hasAttached };
  }

  // ---- donuts (pure: the geometry and the words, no DOM)

  // DONUT_MAX is the most parts a donut shows; past it the smallest are folded into one "Other" part. Six is the
  // most a reader tells apart by colour next to a legend.
  var DONUT_MAX = 6;

  // CATEGORY_SLOT gives every category its colour, fixed whatever else is on the page (colour follows the
  // category, never its rank): slots 1 to 5 of the chart palette in app.css (--c1 ... --c5), "Other" the grey of
  // slot 0. The order of the categories is the order of the tree; neighbours in it were checked for colour-blind
  // separation in both schemes.
  var CATEGORY_SLOT = { compute: 1, storage: 2, network: 3, databases: 4, containers: 5, other: 0 };

  // foldParts keeps at most max parts: when there are more, the max-1 largest stay, in their order, and the rest
  // are returned apart, to be shown as one "Other" part. value gives the amount of a part.
  function foldParts(parts, max, value) {
    var list = (parts || []).slice();
    if (list.length <= max) return { kept: list, rest: [] };
    var order = list.map(function (p, i) { return i; }).sort(function (a, b) { return value(list[b]) - value(list[a]) || a - b; });
    var keep = {};
    order.slice(0, max - 1).forEach(function (i) { keep[i] = true; });
    return { kept: list.filter(function (p, i) { return keep[i]; }), rest: list.filter(function (p, i) { return !keep[i]; }) };
  }

  // donutShares gives the share of each value as a whole percent ("33%"), rounded so that the shares of the
  // positive values add up to 100% (largest remainder); a share under half a percent reads "<1%", a value that is
  // not positive has no share ("").
  function donutShares(values) {
    var sum = 0;
    values.forEach(function (v) { if (v > 0) sum += v; });
    if (!(sum > 0)) return values.map(function () { return ""; });
    var exact = values.map(function (v) { return v > 0 ? v / sum * 100 : 0; });
    var whole = exact.map(Math.floor);
    var left = 100 - whole.reduce(function (s, w) { return s + w; }, 0);
    exact.map(function (e, i) { return i; }).filter(function (i) { return values[i] > 0; })
      .sort(function (a, b) { return (exact[b] - whole[b]) - (exact[a] - whole[a]) || a - b; })
      .slice(0, left).forEach(function (i) { whole[i]++; });
    return values.map(function (v, i) {
      if (!(v > 0)) return "";
      if (exact[i] < 0.5) return "<1%";
      return whole[i] + "%";
    });
  }

  // donutArcs gives each value its arc as fractions of the circle, clockwise from the top: [start, end], or null
  // for a value that is not positive. A positive value gets at least minFrac of the circle so that it stays
  // visible; the others share what is left in proportion.
  function donutArcs(values, minFrac) {
    var pos = values.map(function (v) { return v > 0 ? v : 0; });
    var sum = pos.reduce(function (s, v) { return s + v; }, 0);
    if (!(sum > 0)) return values.map(function () { return null; });
    var min = minFrac || 0;
    var small = pos.map(function (v) { return v > 0 && v / sum < min; });
    var nSmall = small.filter(Boolean).length;
    var bigSum = pos.reduce(function (s, v, i) { return s + (small[i] ? 0 : v); }, 0);
    var room = 1 - nSmall * min;
    var at = 0, last = null;
    var arcs = pos.map(function (v, i) {
      if (!(v > 0)) return null;
      var f = small[i] ? min : v / bigSum * room;
      last = [at, Math.min(at + f, 1)];
      at = last[1];
      return last;
    });
    last[1] = 1; // the last arc closes the circle exactly, whatever the rounding
    return arcs;
  }

  // arcPath is the outline of one slice of a ring centred on (cx, cy) between the radii rIn and rOut, from the
  // fraction a0 to a1 of the circle (clockwise from the top). gap is the width in pixels of the surface gap on each
  // side between two slices; it is the same width at both radii, so the gap has parallel edges.
  function arcPath(cx, cy, rIn, rOut, a0, a1, gap) {
    var span = a1 - a0;
    var g = gap || 0;
    var offO = Math.min(g / 2 / rOut / (2 * Math.PI), span * 0.45), offI = Math.min(g / 2 / rIn / (2 * Math.PI), span * 0.45);
    var pt = function (r, t) { var a = t * 2 * Math.PI; return (cx + r * Math.sin(a)).toFixed(2) + " " + (cy - r * Math.cos(a)).toFixed(2); };
    var large = function (s) { return s > 0.5 ? 1 : 0; };
    return "M" + pt(rOut, a0 + offO) + "A" + rOut + " " + rOut + " 0 " + large(span - 2 * offO) + " 1 " + pt(rOut, a1 - offO) +
      "L" + pt(rIn, a1 - offI) + "A" + rIn + " " + rIn + " 0 " + large(span - 2 * offI) + " 0 " + pt(rIn, a0 + offI) + "Z";
  }

  // historyView turns GET /api/history into the points of the chart over time: one per stored scan that held the
  // item with an estimate, oldest first. scans is the number of stored scans, also those without the item.
  function historyView(h) {
    var pts = [];
    ((h && h.points) || []).forEach(function (p) {
      var t = validTime(p.time);
      if (t === null || !p.present || !p.monthly) return;
      pts.push({ t: t, time: p.time, micro: p.monthly.micro, money: p.monthly, upTo: p.up_to || null, atLeast: !!p.at_least });
    });
    return { points: pts, scans: ((h && h.points) || []).length, currency: (h && h.currency) || "" };
  }

  // niceScale gives the top of a value axis and its step: a round number at or above the largest value, in 4 or 5
  // steps. Amounts are micro-units.
  function niceScale(max) {
    if (!(max > 0)) return { top: 1000000, step: 250000 };
    var raw = max / 4;
    var mag = Math.pow(10, Math.floor(Math.log(raw) / Math.LN10));
    var steps = [1, 2, 2.5, 5, 10];
    var step = mag;
    for (var i = 0; i < steps.length; i++) { step = steps[i] * mag; if (step >= raw) break; }
    return { top: Math.ceil(max / step) * step, step: step };
  }

  // fmtAxis formats an amount of an axis: whole units below 10,000, then compact ("€12K").
  function fmtAxis(micro, currency) {
    var v = micro / 1e6;
    var sym = SYMBOL[currency];
    var wrap = function (t) { return sym ? sym + t : currency ? t + NB + currency : t; };
    if (Math.abs(v) >= 10000) return wrap(fmtNumber(v / 1000, 1) + "K");
    return wrap(fmtNumber(v, v < 10 && v !== Math.round(v) ? 2 : 0));
  }

  // fmtDay is a short date for an axis: "23 Nov".
  function fmtDay(iso) {
    var t = validTime(iso);
    if (t === null) return "";
    var d = new Date(t);
    return d.getUTCDate() + NB + MONTHS[d.getUTCMonth()].slice(0, 3);
  }

  // TABS are the tabs of a resource page, in their order, with their names.
  var TABS = [["cost", "Cost"], ["time", "Over time"], ["usage", "Utilisation"], ["prices", "Prices"], ["findings", "Findings"], ["ai", "AI review"]];

  // hasUsage says whether a measurement holds anything the Utilisation tab can show.
  function hasUsage(u) {
    if (!u) return false;
    var n = function (v) { return typeof v === "number" && isFinite(v); };
    return n(u.cpu_avg) || n(u.cpu_max) || n(u.cpu_p99) || n(u.net_out_gb) || n(u.net_in_gb) ||
      Object.keys(u.extra || {}).some(function (k) { return k !== "net_days"; });
  }

  // tabsFor lists the tabs a resource page shows: Cost and Over time always; Utilisation only when something was
  // measured; Prices only when the server sent options near the resource (alternatives); Findings when the rules
  // found something; AI review always (its tab shows the answer, the button, or the locked state).
  function tabsFor(d, ai) {
    var r = (d && d.resource) || {};
    var out = ["cost", "time"];
    if (hasUsage(r.usage)) out.push("usage");
    if ((d && d.alternatives && d.alternatives.length) || euRowOf(d) || euOthersOf(d)) out.push("prices");
    if (r.findings && r.findings.length) out.push("findings");
    out.push("ai");
    return out;
  }

  // pickTab is the tab the address asks for when the page has it, else the first one.
  function pickTab(want, tabs) { return tabs.indexOf(want) >= 0 ? want : tabs[0]; }

  // UNATTACHED_KINDS are the kinds that cost money on their own while nothing uses them: a disk without a server.
  var UNATTACHED_KINDS = { "aws.ebs.volume": 1, "upcloud.storage": 1, "gcp.compute.disk": 1 };

  // conclusionOf is the one line under the numbers of a resource page, made from the answer of GET /api/resource
  // alone: the estimate, the measured CPU, what it is attached to and the findings. "$33.29 a month. CPU 31% on
  // average over 14 days. 1 finding: oversized."
  function conclusionOf(d) {
    var r = (d && d.resource) || {};
    var out = [];
    if (d && d.monthly) out.push(fmtMoney(d.monthly) + " a month" + (d.up_to ? " + up to " + fmtMoney(d.up_to) : "") + ".");
    else if (d && d.up_to) out.push("Up to " + fmtMoney(d.up_to) + " a month, an upper bound.");
    else out.push("Not priced.");
    if (d && d.monthly && (d.not_priced_reason || r.not_priced_reason)) out.push("Partly not priced.");
    var u = r.usage;
    if (u && typeof u.cpu_avg === "number" && isFinite(u.cpu_avg)) out.push("CPU " + (u.cpu_avg > 0 && u.cpu_avg < 0.5 ? "<1" : fmtNumber(u.cpu_avg, 0)) + "% on average" + (u.days > 0 ? " over " + plural(u.days, "day", "days") : "") + ".");
    var parents = attachedToList(d);
    if (parents.length) out.push("Attached to " + parents.map(function (p) { return p.label; }).join(", ") + ".");
    else if (UNATTACHED_KINDS[r.kind]) out.push("Not attached to any server.");
    var f = r.findings || [];
    if (f.length) {
      var badges = [];
      f.forEach(function (x) { var b = x.badge || "finding"; if (badges.indexOf(b) < 0) badges.push(b); });
      out.push(plural(f.length, "finding", "findings") + ": " + badges.join(", ") + ".");
    }
    return out.join(" ");
  }


  /* ------------------------------------------------------------------ summaries and the comparison with EU clouds (pure) */

  // fmtWhole formats the one number of a summary without cents: "€2,503", "≈ €2,503", "<€1" for an amount under one
  // unit that is not zero. The exact amount stays in the title and under "How this is calculated".
  function fmtWhole(money) {
    if (!money || typeof money.micro !== "number" || !isFinite(money.micro)) return "—";
    var abs = Math.abs(money.micro), sym = SYMBOL[money.currency];
    var wrap = function (t) { return sym ? sym + t : money.currency ? t + NB + money.currency : t; };
    if (abs > 0 && abs < 500000) return "<" + wrap("1");
    var units = Math.round(abs / 1e6);
    return (approx(money) ? "≈" + NB : "") + (money.micro < 0 && units > 0 ? "-" : "") + wrap(groupThousands(String(units)));
  }

  // summaryTotal is the one number of a summary: the single total, or, when the accounts are shown in their own
  // currencies and do not share one, the total of the same accounts in EUR (eur, converted by the server at the ECB
  // rate), marked as converted. null when there is neither.
  function summaryTotal(parts, eur) {
    if (parts && parts.length === 1) return parts[0];
    if (parts && parts.length > 1 && eur && typeof eur.micro === "number") return { micro: eur.micro, currency: eur.currency, converted: true };
    return null;
  }

  // summaryDetail is the whole statement behind the one number, for its title and its details: "at least €8.10 +
  // $2,903.03 per month, + up to $25.00 upper bound, not in the total".
  function summaryDetail(parts, upTo, atLeast) {
    var out = (atLeast ? "at least " : "") + (parts && parts.length ? fmtMoneyList(parts) : "—") + " per month";
    if (upTo && upTo.length) out += ", + up to " + fmtMoneyList(upTo) + " " + UPPER_NOTE;
    return out;
  }

  // euRowOf is the comparison of a resource with the EU clouds (eu_compare of GET /api/resource) when it was
  // compared; null otherwise.
  function euRowOf(d) {
    var r = d && d.eu_compare;
    return r && r.compared && r.cells && r.cells.length ? r : null;
  }

  // rangeText is an estimate that may be a range: "€968.99" or "€1,647.01–€1,767.01" ("≈" once, in front).
  function rangeText(lo, hi, whole) {
    if (!lo) return "—";
    var f = whole ? fmtWhole : fmtMoney;
    if (!hi || hi.micro === lo.micro) return f(lo);
    var h2 = { micro: hi.micro, currency: hi.currency, converted: false };
    var l2 = { micro: lo.micro, currency: lo.currency, converted: false };
    var text = f(l2) + "–" + f(h2);
    return (approx(lo) || approx(hi) ? "≈" + NB : "") + text;
  }

  // pctWords is a difference in percent as the server computed it: "−59%", "−31% to −26%", "+4%".
  function pctWords(lo, hi) {
    var one = function (v) { var r = Math.round(v); return r < 0 ? "−" + (-r) + "%" : r > 0 ? "+" + r + "%" : "±0%"; };
    if (typeof lo !== "number" || !isFinite(lo)) return "";
    if (typeof hi !== "number" || !isFinite(hi) || Math.round(lo) === Math.round(hi)) return one(lo);
    return one(lo) + " to " + one(hi);
  }

  // compareView gives the summary of GET /api/compare: one bar for the compared part of AWS and one per EU
  // provider (low and high: a range where rough estimates went in), the largest amount for the scale, and the
  // coverage line. Every amount and percentage is one the server sent.
  function compareView(c) {
    if (!c || !c.aws_compared) return { rows: [], max: 0, coverage: "", empty: true };
    var rows = [{ id: "aws", label: "AWS", sub: "the compared part", low: c.aws_compared, high: c.aws_compared, pct: "" }];
    (c.providers || []).forEach(function (p) {
      rows.push({ id: p.id, label: p.name, sub: p.location || "", low: p.low, high: p.high, pct: pctWords(p.diff_pct_low, p.diff_pct_high) });
    });
    var max = 0;
    rows.forEach(function (r) { [r.low, r.high].forEach(function (m) { if (m && m.micro > max) max = m.micro; }); });
    var share = Math.round((c.share || 0) * 100);
    var coverage = "Compared " + fmtNumber(c.compared || 0, 0) + " of " + plural(c.resources || 0, "AWS resource", "AWS resources") +
      ", " + share + "% of the AWS run rate of " + (c.at_least ? "at least " : "") + fmtMoney(c.aws) + " per month.";
    return { rows: rows, max: max, coverage: coverage, empty: false };
  }

  // euFromOf is the green "from ≈ €X on EU clouds" of a header: the lowest EU estimate (the low end of the
  // cheapest provider) and the four providers, from a row of the comparison (one resource) or a whole comparison
  // (an account, all accounts; then with its coverage). null when nothing was compared.
  function euFromOf(x) {
    if (!x) return null;
    var items, best, share = null;
    if (x.cells) {
      if (!x.compared || !x.cells.length || !(x.cheapest >= 0)) return null;
      items = x.cells.map(function (c) { return { name: c.name || c.provider, plan: c.plan || "", low: c.low, high: c.high }; });
      best = items[x.cheapest];
    } else {
      if (!x.aws_compared || !x.providers || !(x.cheapest >= 0)) return null;
      items = x.providers.map(function (p) { return { name: p.name, plan: "", low: p.low, high: p.high }; });
      best = items[x.cheapest];
      share = Math.round((x.share || 0) * 100);
    }
    if (!best || !best.low) return null;
    return { from: best.low, best: best, items: items, coverage: share === null ? "" : "for " + share + "% of the cost", call: x.call || null };
  }

  // compareCells gives the cells of one row of the comparison table in the order of the providers, and which of
  // them is the lowest (by its high end; none when they tie).
  function compareCells(c, row) {
    var by = {};
    ((row && row.cells) || []).forEach(function (x) { by[x.provider] = x; });
    var cells = ((c && c.providers) || []).map(function (p) { return { provider: p, cell: by[p.id] || null }; });
    var best = -1, min = Infinity, tie = false;
    cells.forEach(function (x, i) {
      if (!x.cell || !x.cell.high) return;
      var v = x.cell.high.micro;
      if (v < min) { min = v; best = i; tie = false; } else if (v === min) tie = true;
    });
    return { cells: cells, best: tie ? -1 : best };
  }

  // PRICE_GROUPS names the groups of the Prices tab, in their order.
  var PRICE_GROUPS = [["now", "Now"], ["region", "Same type, other regions"], ["size", "Other sizes"], ["family", "Other families"], ["eu", "EU-owned clouds"], ["others", "Other EU clouds"], ["eu-cloud", "EU-owned clouds, nearest size"]];

  // euOptions turns the comparison of a resource with the EU clouds (eu_compare) into rows of the Prices tab: one
  // per provider, with its plan, size, location, price (a range for a rough estimate) and its difference to the
  // compared AWS amount, all as the server sent them.
  function euOptions(row, group) {
    return (row.cells || []).map(function (x) {
      return { label: (x.name || x.provider) + " " + (x.plan || ""), type: x.plan || "", provider: x.provider, vcpu: x.vcpu || 0, memory_gib: x.memory_gib || 0,
        region: x.location || "", shown: x.low, high: x.high, diff: x.diff_low, diff_high: x.diff_high, diff_pct: x.diff_pct_low, diff_pct_high: x.diff_pct_high,
        group: group || "eu", match: x.match, rough: !!row.rough };
    });
  }

  // euOthersOf is the comparison of a resource on an EU-owned cloud (UpCloud) with the other EU-owned clouds
  // (eu_others of GET /api/resource); null without one.
  function euOthersOf(d) {
    var r = d && d.eu_others;
    return r && r.compared && r.cells && r.cells.length ? r : null;
  }

  // othersOptions are the rows of the group "Other EU clouds": UpCloud's own list price in the index when it differs
  // from the scanned one, then the other providers. Plain rows: no highlight, nothing to choose.
  function othersOptions(o) {
    var out = [];
    if (o.reference) {
      var x = o.reference;
      out.push({ label: (x.name || "UpCloud") + " " + (x.plan || ""), type: x.plan || "", provider: x.provider, vcpu: x.vcpu || 0, memory_gib: x.memory_gib || 0,
        region: x.location || "", shown: x.low, diff: x.diff_low, diff_pct: x.diff_pct_low, group: "others", match: x.match, note: "list price in the index" });
    }
    return out.concat(euOptions(o, "others"));
  }

  // pricesView gives the Prices tab its rows: the options the server sent (alternatives of GET /api/resource),
  // grouped, the current one first in its group, each with its amount and its difference to now as the server
  // computed them (shown, diff, diff_pct). max is the largest amount, for the bars; amounts in another currency
  // than the current one are not compared.
  function pricesView(d) {
    var eu = euRowOf(d);
    var others = eu ? null : euOthersOf(d);
    // With a comparison of the resource with the EU clouds (eu_compare), that comparison stands for the EU clouds;
    // the nearest basket rows of the alternatives are not shown a second time.
    var alts = ((d && d.alternatives) || []).filter(function (a) { return !(eu || others) || a.group !== "eu-cloud"; });
    if (others) {
      if (!alts.some(function (a) { return a.current; })) {
        var ro = (d && d.resource) || {};
        var rf = others.reference || {};
        alts = [{ label: others.type || ro.type || ro.kind_label || "Now", type: others.type || "", group: "now", current: true, shown: others.compared, region: ro.zone || ro.region || "",
          vcpu: rf.vcpu || 0, memory_gib: rf.memory_gib || 0, note: others.what }].concat(alts);
      }
      alts = alts.concat(othersOptions(others));
    }
    if (eu) {
      // Without options near the resource, the compared AWS amount is the "now" row the EU options stand against.
      if (!alts.some(function (a) { return a.current; })) {
        var r = (d && d.resource) || {};
        alts = [{ label: eu.type || r.type || r.kind_label || "Now", type: eu.type || "", group: "now", current: true, shown: eu.compared, region: r.region || "", note: eu.what }].concat(alts);
      }
      alts = alts.concat(euOptions(eu));
    }
    var current = alts.filter(function (a) { return a.current; })[0] || null;
    var cur = current && current.shown ? current.shown.currency : (d && d.currency) || "";
    var max = 0;
    alts.forEach(function (a) { [a.shown, a.high].forEach(function (m) { if (m && m.currency === cur && m.micro > max) max = m.micro; }); });
    var groups = [];
    PRICE_GROUPS.forEach(function (g) {
      var rows = alts.filter(function (a) { return (a.group || "region") === g[0]; });
      rows.sort(function (a, b) { return (b.current ? 1 : 0) - (a.current ? 1 : 0); });
      if (rows.length) groups.push({ key: g[0], label: g[1], rows: rows });
    });
    var known = {};
    PRICE_GROUPS.forEach(function (g) { known[g[0]] = 1; });
    var rest = alts.filter(function (a) { return !known[a.group || "region"]; });
    if (rest.length) groups.push({ key: "other", label: "Other options", rows: rest });
    var basket = alts.filter(function (a) { return a.group === "eu-cloud"; })[0] || null;
    return { groups: groups, current: current, max: max, currency: cur, eu: basket, compare: eu, others: others };
  }

  // diffText words the difference of an option to what the resource runs on now: "now" for the current one,
  // "-$12.40 (-15%)" or "+$3.00 (+4.2%)", "same" for no difference, a dash when the server could not compare.
  function diffText(a) {
    if (a && a.current) return "now";
    if (a && a.diff_high && a.diff && a.diff_high.micro !== a.diff.micro && typeof a.diff_pct === "number") return pctWords(a.diff_pct, a.diff_pct_high);
    if (!a || !a.diff || typeof a.diff.micro !== "number") return "—";
    if (a.diff.micro === 0) return "same";
    var sign = a.diff.micro < 0 ? "−" : "+";
    var abs = { micro: Math.abs(a.diff.micro), currency: a.diff.currency, converted: a.diff.converted };
    var pct = typeof a.diff_pct === "number" && isFinite(a.diff_pct) ? " (" + sign + fmtNumber(Math.abs(a.diff_pct), 1) + "%)" : "";
    return (approx(abs) ? "≈" + NB : "") + sign + fmtMicro(abs.micro, abs.currency) + pct;
  }

  // memText is the memory of an option: "8 GiB", "0.5 GiB".
  function memText(gib) { return typeof gib === "number" && gib > 0 ? fmtNumber(gib, 2) + NB + "GiB" : "—"; }

  // NOT_INCLUDED_LINE says what a report of one resource leaves out, besides what its lines say themselves.
  var REPORT_FOOT = "Estimate at public list prices, made by CostMap from a read-only scan. Not an invoice.";

  // reportOf builds the written report of a resource from GET /api/resource and GET /api/history (which may be
  // null while it loads), with no AI: sections of plain sentences that the page shows under the diagram and that
  // "Copy report" copies as text. Every amount in it is one the server sent.
  function reportOf(d, hist, opt) {
    opt = opt || {};
    var r = (d && d.resource) || {};
    var name = r.name || r.short_id || r.id || "Resource";
    var sections = [];
    var what = [];
    var kind = r.kind_label ? "One of the " + r.kind_label + " of " + (d.account_name || "the account") : "A resource of " + (d.account_name || "the account");
    var facts = [r.type ? "type " + r.type : "", r.zone ? "in " + r.zone : r.region ? "in " + r.region : "", r.state ? "state " + r.state : ""].filter(Boolean);
    what.push(kind + (facts.length ? ": " + facts.join(", ") : "") + ".");
    if (r.created && fmtDate(r.created)) what.push("Created " + fmtDate(r.created) + ".");
    if ((r.addresses || []).length) what.push("Addresses: " + r.addresses.join(", ") + ".");
    var parents = attachedToList(d);
    if (parents.length) what.push("Attached to " + parents.map(function (p) { return p.label + (p.type ? " (" + p.type + ")" : ""); }).join(", ") + ".");
    what.push("Id: " + (r.id || "") + ".");
    sections.push({ id: "what", title: "What it is", items: what });

    var est = [];
    if (d && d.monthly) est.push("Estimate: " + fmtMoney(d.monthly) + " per month" + (r.lines && r.lines.length ? ", " + basisSummary(r.lines) : "") + ".");
    var upTo = upToText(d);
    if (upTo) est.push((d.monthly ? "Plus " + upTo.replace(/^\+ /, "") : "Only an upper bound: " + upTo) + " (" + UPPER_NOTE + ").");
    var np = notPricedNotice(d);
    if (np) est.push(np);
    var hint = currencyHint(d);
    if (hint) est.push(hint);
    sections.push({ id: "estimate", title: "Estimate per month and why", items: est, lines: (r.lines || []).map(function (l, i) { return lineSentence(l, (d.line_amounts || [])[i], (d.line_units || [])[i]); }) });

    if (d && d.attached && d.attached.length) {
      var att = [];
      if (d.with_attached) att.push("With attached items: " + fmtMoney(d.with_attached) + " per month.");
      d.attached.forEach(function (a) {
        att.push((a.label || a.resource) + (a.type ? " (" + a.type + ")" : "") + ": " + refAmount(a.monthly, a.up_to).replace(/^\(|\)$/g, "") + (a.ref_to ? ", counted under " + a.ref_to.replace(/^→\s*/, "") : "") + ".");
      });
      att.push("Attached items are counted in their own category; they add to this resource here and nowhere else.");
      sections.push({ id: "attached", title: "Attached items", items: att });
    }

    if (r.billed) {
      var billed = fmtMicro(r.billed.amount_micro, r.billed.currency);
      if (d.billed_shown && d.billed_shown.currency !== r.billed.currency) billed += " (" + fmtMoney(d.billed_shown) + ")";
      sections.push({ id: "billed", title: "Billed so far", items: ["Billed so far" + (r.billed.period ? " in " + periodName(r.billed.period, opt.now || Date.now()) : "") + ": " + billed +
        (r.billed.hours ? " for " + fmtNumber(r.billed.hours, 1) + " hours" : "") + ". Reported by the provider; not part of the estimate."] });
    }

    var hv = historyView(hist);
    if (hist) {
      var over = [];
      if (hv.points.length > 1) {
        var a = hv.points[0], b = hv.points[hv.points.length - 1];
        over.push("Estimate in " + plural(hv.points.length, "stored scan", "stored scans") + ": " + fmtMoney(a.money) + " on " + fmtDate(a.time) + ", " + fmtMoney(b.money) + " on " + fmtDate(b.time) + ".");
        var lo = hv.points.reduce(function (m, p) { return p.micro < m.micro ? p : m; }), hi = hv.points.reduce(function (m, p) { return p.micro > m.micro ? p : m; });
        if (lo.micro !== hi.micro) over.push("Lowest " + fmtMoney(lo.money) + " (" + fmtDate(lo.time) + "), highest " + fmtMoney(hi.money) + " (" + fmtDate(hi.time) + ").");
        if (hv.scans > hv.points.length) over.push(plural(hv.scans - hv.points.length, "stored scan", "stored scans") + " did not hold this resource or had no estimate for it.");
        over.push("All points are converted at today's rate, so a change between them is a change of the estimate.");
      } else over.push(ONE_SCAN);
      sections.push({ id: "time", title: "Over time", items: over });
    }

    if (r.usage) {
      var uv = usageView(r.usage);
      var ut = uv.windows.slice();
      uv.pairs.forEach(function (p) { if (p[1]) ut.push(p[0] + ": " + p[1] + "."); });
      sections.push({ id: "usage", title: "Utilisation", items: ut });
    }

    if (r.findings && r.findings.length) {
      sections.push({ id: "findings", title: "Findings", items: r.findings.map(function (f, i) {
        var dot = function (s) { s = String(s || "").trim(); return !s || /[.!?]$/.test(s) ? s : s + "."; };
        return [dot((f.badge ? "[" + f.badge + "] " : "") + (f.title || "Finding")), dot(f.evidence), dot(savingText(f, (d.savings || [])[i]))].filter(Boolean).join(" ");
      }) });
    }

    var not = [SCOPE_NOTE];
    if (d && d.up_to) not.push("Upper bounds are shown beside the estimate and are in no total.");
    if (opt.notCovered) not.push(opt.notCovered);
    sections.push({ id: "not", title: "What is not included", items: not });
    return { title: name, sub: [r.kind_label, d && d.account_name].filter(Boolean).join(" · "), sections: sections, foot: REPORT_FOOT };
  }

  // basisSummary says which kinds of counted lines the estimate holds, in the words of the page.
  function basisSummary(lines) {
    var list = false, usage = false;
    lines.forEach(function (l) { if (!l.upper_bound) { list = list || l.basis === "list"; usage = usage || l.basis === "usage"; } });
    return list && usage ? "list price and measured usage" : usage ? "measured usage at list price" : list ? "at list price" : "no counted line";
  }

  // lineSentence words one cost line for the report: amount, quantity, unit price, formula, basis, source, date.
  function lineSentence(l, shown, unit) {
    var parts = [(l.component || "Cost line") + ": " + lineAmount(l, shown)];
    if (l.basis !== "none" && l.basis !== "included" && l.basis !== "free") {
      parts.push(lineQuantity(l, unit) + " at " + fmtUnitPrice(l.unit_price, l.currency) + (l.hours > 0 ? " per hour for " + fmtNumber(l.hours, 2) + " hours" : l.unit ? " per " + l.unit : ""));
    }
    if (l.formula) parts.push("formula " + l.formula);
    parts.push(basisWord(l.basis) + (l.window ? ", " + l.window : "") + (l.upper_bound ? ", " + UPPER_NOTE : ""));
    if (l.source) parts.push("source: " + String(l.source).replace(/\.\s*$/, ""));
    if (l.price_date) parts.push("price data of " + l.price_date);
    var text = parts.join("; ") + ".";
    if (l.note) text += " " + l.note;
    return text;
  }

  // reportText is the report as plain text, for "Copy report".
  function reportText(rep) {
    var out = [rep.title, rep.sub, ""];
    rep.sections.forEach(function (s) {
      out.push(s.title.toUpperCase());
      s.items.forEach(function (t) { out.push("- " + t); });
      (s.lines || []).forEach(function (t) { out.push("  * " + t); });
      out.push("");
    });
    out.push(rep.foot);
    return out.filter(function (l, i) { return !(l === "" && out[i - 1] === ""); }).join("\n").replace(/ /g, " ");
  }

  // DEMO_HISTORY labels the charts over time of the demo, whose earlier scans "costmap demo" makes up.
  var DEMO_HISTORY = "Demo data: the earlier scans are made up, like everything in the demo.";

  // ONE_SCAN replaces the chart over time while only one scan is stored.
  var ONE_SCAN = "One scan so far. The chart fills in as you scan again.";

  // AWS_PROFILE_EXAMPLE and its companion are the lines step 2 of "Add an AWS account" shows for ~/.aws/config.
  // Placeholders are in angle brackets.
  var AWS_ROLE_EXAMPLE = "[profile costmap]\nregion = eu-central-1\nrole_arn = arn:aws:iam::<ACCOUNT-ID>:role/<READ-ONLY-ROLE>\nsource_profile = <PROFILE-THAT-MAY-ASSUME-THE-ROLE>\n";
  var AWS_SSO_EXAMPLE = "[profile costmap]\nregion = eu-central-1\nsso_session = <SSO-SESSION>\nsso_account_id = <ACCOUNT-ID>\nsso_role_name = <READ-ONLY-PERMISSION-SET>\n\n[sso-session <SSO-SESSION>]\nsso_start_url = <YOUR-AWS-ACCESS-PORTAL-URL>\nsso_region = <REGION-OF-IAM-IDENTITY-CENTER>\n";

  // UPCLOUD_TOKENS_URL is the page of the UpCloud Control Panel where API tokens are made (Account > API tokens;
  // in a workspace: Workspace settings > API tokens). UPCLOUD_ADVICE is the one line of advice beside it.
  var UPCLOUD_TOKENS_URL = "https://hub.upcloud.com/account/api-tokens";
  // EU_COMPARED are the providers whose resources the server compares with the EU clouds (eu_compare).
  var EU_COMPARED = { aws: 1, gcp: 1 };
  // The Google Cloud flow: the command that signs in Application Default Credentials, the custom role on GitHub
  // and the roles that are enough.
  var GCP_ADC_CMD = "gcloud auth application-default login";
  var GCP_PERMS_URL = "https://github.com/moveinfra/costmap/blob/main/docs/gcp-permissions.json";
  var GCP_ROLES = "Read-only access is enough: roles/viewer and roles/cloudsql.viewer on the project, or the custom role in gcp-permissions.json. With your own Google account and a quota project, also roles/serviceusage.serviceUsageConsumer on the quota project.";
  var UPCLOUD_ADVICE = "Set an expiry and an allowed IP range. UpCloud tokens cannot be read-only; CostMap sends only GET requests.";

  // The setup of an AWS account asks for the stack every SETUP_POLL_MS while the page is open, for at most
  // SETUP_POLL_MAX_MS.
  var SETUP_POLL_MS = 4000;

  // COMING_SOON are the providers the "Add an account" page names as planned, as tiles that cannot be chosen.
  var COMING_SOON = ["Microsoft Azure", "Hetzner", "Scaleway", "OVHcloud", "DigitalOcean"];
  var SETUP_POLL_MAX_MS = 30 * 60 * 1000;

  // setupPhase says which step of the AWS setup is next: "pick" (no base profile signed in yet, or it cannot be
  // used), "create" (the stack is not complete), "profile" (the lines can be added), "done".
  function setupPhase(st) {
    if (!st || !st.start || st.start.stop) return "pick";
    if (st.done) return "done";
    if (st.stack && st.stack.state === "complete" && st.stack.profile) return "profile";
    return "create";
  }

  // stackLine is the status line of the stack: {cls, text}, or null before anything was asked.
  function stackLine(stack, polling) {
    if (!stack) return polling ? { cls: "info", text: "Waiting for the stack…" } : null;
    switch (stack.state) {
      case "waiting": return { cls: "info", text: polling ? "Waiting for the stack… " + (stack.message || "") : (stack.message || "No stack yet.") };
      case "creating": return { cls: "info", text: stack.message || "Creating the stack…" };
      case "complete": return { cls: "ok", text: stack.message || "The stack is complete." };
      case "failed": return { cls: "err", text: stack.message || "The stack did not complete." };
    }
    return { cls: "info", text: stack.message || "" };
  }

  // profilePreview is the section the setup appends to ~/.aws/config (internal/awssetup, Profile.Lines).
  function profilePreview(account, base, region, roleArn) {
    return "[profile costmap-" + account + "]\nrole_arn = " + roleArn + "\nsource_profile = " + base + "\nregion = " + region + "\n";
  }

  // hoursFor gives the hours-per-month conventions of the tree ("Demo AWS 730; Demo UpCloud 672 for server plans,
  // 720 otherwise") for one account, without its name; all of them without an account.
  function hoursFor(hours, accountName) {
    if (!hours || !accountName) return hours || "";
    var own = String(hours).split("; ").filter(function (p) { return p.indexOf(accountName + " ") === 0; });
    return own.length ? own.map(function (p) { return p.slice(accountName.length + 1); }).join("; ") : hours;
  }
  /* ------------------------------------------------------------------ the static demo of the website (pure) */

  // The demo on the website (moveinfra.eu/costmap/demo/) runs this page without CostMap behind it: "costmap
  // export-demo" writes the answers of "costmap demo" into files under data/ and puts the tag
  // <meta name="costmap-mode" content="static-demo"> into the index.html of that bundle. Only this tag switches the
  // page into its static mode, in which every GET is read from its file and nothing is written. The local page
  // never has the tag: there every request goes to CostMap as it always did.
  var STATIC_MODE = "static-demo";
  var DEMO_TEXT = "This is a demo with made-up data. Install CostMap to see your own accounts.";
  var DEMO_STRIP = "Demo with made-up accounts. Nothing here is real.";
  var EARLY_ACCESS = "Install CostMap";
  var EARLY_ACCESS_HREF = "/costmap/#install";
  var OPEN_EDITION = "open";
  var PRO_URL = "https://moveinfra.eu/costmap/";
  // The call to action of the comparison with the EU clouds (eucompare.CallURL): a plain link, nothing is sent.
  var CALL_URL = "https://moveinfra.eu/?ref=costmap#call";
  var CALL_TEXT = "Book a free call about the move";
  var CALL_SUB = "opens moveinfra.eu";
  var CALL_OFFER = "Get CostMap Pro free for one month after the call.";
  var GCLOUD_INSTALL_URL = "https://cloud.google.com/sdk/docs/install";

  // LINK_RE finds the addresses a message from the server may hold that the page turns into links: the pages of the
  // Google Cloud console where an API is enabled, and the install guide of the gcloud CLI. Any other text stays text.
  var LINK_RE = /https:\/\/(?:console\.cloud\.google\.com\/apis\/library\/|cloud\.google\.com\/sdk\/)[A-Za-z0-9._~%\/?=&-]*[A-Za-z0-9\/=_-]/g;

  // textLinks splits a message into text and link parts: [{text}] or {url}.
  function textLinks(s) {
    s = String(s == null ? "" : s);
    var out = [], last = 0, m;
    LINK_RE.lastIndex = 0;
    while ((m = LINK_RE.exec(s)) !== null) {
      if (m.index > last) out.push({ text: s.slice(last, m.index) });
      out.push({ url: m[0] });
      last = m.index + m[0].length;
    }
    if (last < s.length || !out.length) out.push({ text: s.slice(last) });
    return out;
  }

  // linkText builds a message with its links (opened in a new tab, which the local page leaves to the system browser).
  function linkText(s) {
    return textLinks(s).map(function (p) {
      return p.url ? h("a", { href: p.url, target: "_blank", rel: "noopener noreferrer", class: "msg-link", text: p.url.indexOf("console.cloud.google.com") >= 0 ? "Open the API page" : p.url }) : document.createTextNode(p.text);
    });
  }
  var PRO_TEXT = "Available in CostMap Pro (the official build)";
  var STATIC_EXPORTS = { csv: "data/export.csv", json: "data/export.json", "lines-json": "data/export-lines.json" };

  // pageMode reads the switch from the document: "static-demo", or "" for the local page.
  function pageMode(doc) {
    var m = doc && typeof doc.querySelector === "function" ? doc.querySelector('meta[name="costmap-mode"]') : null;
    return m && m.getAttribute("content") === STATIC_MODE ? STATIC_MODE : "";
  }

  // ownValue is the value of a key of a map from JSON, never one of the names every object has ("constructor").
  function ownValue(map, key) {
    return map && typeof key === "string" && Object.prototype.hasOwnProperty.call(map, key) ? map[key] : "";
  }

  // staticFile gives the file of the static demo that holds the answer of a GET request of the page, relative to
  // the page, or "" when the demo has none (for example an id that is in no scan). The layout is the one
  // internal/staticdemo writes; index is its data/index.json, which names the file of each resource and account.
  function staticFile(path, index) {
    var s = String(path || "");
    var q = s.indexOf("?");
    var route = q < 0 ? s : s.slice(0, q);
    var params = {};
    if (q >= 0) s.slice(q + 1).split("&").forEach(function (kv) {
      if (!kv) return;
      var i = kv.indexOf("=");
      try { params[decodeURIComponent(i < 0 ? kv : kv.slice(0, i))] = i < 0 ? "" : decodeURIComponent(kv.slice(i + 1)); } catch (e) { /* a broken escape is left out */ }
    });
    var cur = ownValue(params, "currency");
    var curOK = cur === "EUR" || cur === "USD" || cur === "native";
    var stem = function (map, id) { var v = ownValue(map, id); return /^[0-9a-f]{16}$/.test(v) ? v : ""; };
    var ix = index || {};
    var id;
    switch (route) {
      case "/api/state": return "data/state.json";
      case "/api/gaps": return "data/gaps.json";
      case "/api/policy": return "data/policy.json";
      case "/api/export": return ownValue(STATIC_EXPORTS, ownValue(params, "format") || "csv");
      case "/api/view": return curOK && !ownValue(params, "account") ? "data/view." + cur + ".json" : "";
      case "/api/findings": return curOK ? "data/findings." + cur + ".json" : "";
      case "/api/compare":
        if (!curOK) return "";
        if (ownValue(params, "account")) { id = stem(ix.accounts, params.account); return id ? "data/compare-account/" + id + "." + cur + ".json" : ""; }
        return "data/compare." + cur + ".json";
      case "/api/resource":
        id = stem(ix.resources, ownValue(params, "id"));
        return curOK && id ? "data/resource/" + id + "." + cur + ".json" : "";
      case "/api/advisor/example":
        // The stored example answer of the AI review of one resource (data/advice/), made when the demo was made.
        id = stem(ix.advice, ownValue(params, "id"));
        return id ? "data/advice/" + id + ".json" : "";
      case "/api/history":
        if (!curOK) return "";
        if (ownValue(params, "id")) { id = stem(ix.resources, params.id); return id ? "data/history/" + id + "." + cur + ".json" : ""; }
        id = stem(ix.accounts, ownValue(params, "account"));
        return id ? "data/account/" + id + "." + cur + ".json" : "";
    }
    return "";
  }

  // requestPlan says what the page does with a request: fetch {url, options}, or, in the static demo, nothing at
  // all for a write ({blocked}) and nothing for a GET the demo has no file for ({missing}). Without the static
  // mode the request goes to CostMap exactly as it is.
  function requestPlan(mode, method, path, body, index) {
    if (mode !== STATIC_MODE) return { url: path, options: requestOptions(method, body) };
    if (method !== "GET") return { blocked: true };
    var file = staticFile(path, index);
    if (!file) return { missing: true };
    return { url: file, options: { method: "GET", headers: { Accept: "application/json" }, credentials: "same-origin" } };
  }

  // exportHref is the address of an export: the API of CostMap, or the exported file of the static demo.
  function exportHref(mode, format) {
    return mode === STATIC_MODE ? ownValue(STATIC_EXPORTS, format) : "/api/export?format=" + format;
  }

  var pure = {
    pageMode: pageMode, staticFile: staticFile, requestPlan: requestPlan, exportHref: exportHref, STATIC_MODE: STATIC_MODE, DEMO_TEXT: DEMO_TEXT,
    DEMO_STRIP: DEMO_STRIP, EARLY_ACCESS_HREF: EARLY_ACCESS_HREF, PRO_URL: PRO_URL, PRO_TEXT: PRO_TEXT, accountsWord: accountsWord,
    requestOptions: requestOptions, isCancelled: isCancelled, scanOutcome: scanOutcome, scanStepsLine: scanStepsLine, scanBar: scanBar,
    regionLine: regionLine, stepsFinal: stepsFinal, accountState: accountState, accountFacts: accountFacts, secretPlace: secretPlace, usageView: usageView,
    DEMO_NOTE: DEMO_NOTE, SESSION_LOST: SESSION_LOST, NOT_SIGNED_IN: NOT_SIGNED_IN, SCOPE_NOTE: SCOPE_NOTE, NOT_COVERED_PREFIX: NOT_COVERED_PREFIX,
    SAVING_TOTAL_NOTE: SAVING_TOTAL_NOTE, UPPER_NOTE: UPPER_NOTE, ONE_SCAN: ONE_SCAN, displayCurrency: displayCurrency, currencyParam: currencyParam,
    currencyWords: currencyWords, billedScope: billedScope, gapBadgeClass: gapBadgeClass, gapWord: gapWord, previewSize: previewSize, previewCost: previewCost,
    notPricedNotice: notPricedNotice, refAmount: refAmount, amountParts: amountParts, totalParts: totalParts, fmtMoneyList: fmtMoneyList, inTotals: inTotals,
    mixedCurrencies: mixedCurrencies, approx: approx, upToText: upToText, lineQuantity: lineQuantity, attachedToList: attachedToList, lineAmount: lineAmount,
    savingText: savingText, currencyHint: currencyHint, controlName: controlName, fmtMicro: fmtMicro, fmtMoney: fmtMoney, fmtNumber: fmtNumber,
    fmtUnitPrice: fmtUnitPrice, basisWord: basisWord, plural: plural, fmtAgo: fmtAgo, fmtDate: fmtDate, periodName: periodName, validTime: validTime,
    splitScope: splitScope, parseRoute: parseRoute, href: href, initials: initials, accountHealth: accountHealth, healthWords: healthWords,
    accountNode: accountNode, kindKey: kindKey, categoryKey: categoryKey, categoriesOf: categoriesOf, navCounts: navCounts, freeRow: freeRow,
    listRows: listRows, sortRows: sortRows, topBy: topBy, resourceRows: resourceRows, compositionOf: compositionOf, historyView: historyView,
    hoursFor: hoursFor, niceScale: niceScale, fmtAxis: fmtAxis, fmtDay: fmtDay, reportOf: reportOf, reportText: reportText, lineSentence: lineSentence,
    TABS: TABS, fmtWhole: fmtWhole, summaryTotal: summaryTotal, summaryDetail: summaryDetail, euRowOf: euRowOf, rangeText: rangeText,
    pctWords: pctWords, compareView: compareView, euOptions: euOptions, euFromOf: euFromOf, euOthersOf: euOthersOf, othersOptions: othersOptions, compareCells: compareCells, CALL_URL: CALL_URL, CALL_OFFER: CALL_OFFER, textLinks: textLinks, hasUsage: hasUsage, tabsFor: tabsFor, pickTab: pickTab, conclusionOf: conclusionOf, pricesView: pricesView, diffText: diffText, memText: memText,
    DONUT_MAX: DONUT_MAX, CATEGORY_SLOT: CATEGORY_SLOT, foldParts: foldParts, donutShares: donutShares, donutArcs: donutArcs, arcPath: arcPath,
    UPCLOUD_TOKENS_URL: UPCLOUD_TOKENS_URL, UPCLOUD_ADVICE: UPCLOUD_ADVICE, setupPhase: setupPhase, stackLine: stackLine, COMING_SOON: COMING_SOON, profilePreview: profilePreview,
    providerLabel: providerLabel, providerBadge: providerBadge, gcpRequest: gcpRequest, GCP_ADC_CMD: GCP_ADC_CMD, GCP_PERMS_URL: GCP_PERMS_URL,
    GCP_ROLES: GCP_ROLES, EU_COMPARED: EU_COMPARED, ADD_PROVIDERS: ADD_PROVIDERS
  };
  if (typeof module === "object" && module && module.exports) { module.exports = pure; return; }

  /* ------------------------------------------------------------------ DOM helpers */

  var BOOL_PROPS = { disabled: 1, hidden: 1, checked: 1, open: 1, required: 1, selected: 1 };
  // The name of the SVG namespace (a name, not an address: nothing is requested from it).
  var SVGNS = ["http:", "", "www.w3.org", "2000", "svg"].join("/");

  // MODE is "static-demo" in the demo of the website (see pageMode) and "" in the local page. STATIC is its short
  // form. DEMO holds the index of the demo's files and the time the demo was made, which is the clock of the static
  // page: its made-up scans do not age.
  var MODE = pageMode(document);
  var STATIC = MODE === STATIC_MODE;
  var DEMO = { index: null, loading: null, made: 0 };

  function $(id) { return document.getElementById(id); }
  function announce(text) { var s = $("status"); s.textContent = ""; setTimeout(function () { s.textContent = text; }, 30); }
  function now() { return STATIC && DEMO.made ? DEMO.made : Date.now(); }

  // svg builds an SVG element with the DOM API. Attributes are set one by one; no markup is parsed.
  function svg(tag, attrs) {
    var el = document.createElementNS(SVGNS, tag);
    Object.keys(attrs || {}).forEach(function (k) { if (attrs[k] != null) el.setAttribute(k, String(attrs[k])); });
    for (var i = 2; i < arguments.length; i++) appendOne(el, arguments[i]);
    return el;
  }

  // ICONS are drawn with strokes of the current text colour, 24 units square.
  var ICONS = {
    home: ["M4 11l8-7 8 7", "M6 10v10h12V10", "M10 20v-6h4v6"],
    plus: ["M12 5v14", "M5 12h14"],
    settings: ["M12 9a3 3 0 1 0 0 6a3 3 0 1 0 0-6z", "M12 3v3", "M12 18v3", "M3 12h3", "M18 12h3", "M5.6 5.6l2.1 2.1", "M16.3 16.3l2.1 2.1", "M5.6 18.4l2.1-2.1", "M16.3 7.7l2.1-2.1"],
    advisor: ["M9 18h6", "M10 21h4", "M12 3a6 6 0 0 0-3.5 10.9c.6.5 1 1.2 1 2.1h5c0-.9.4-1.6 1-2.1A6 6 0 0 0 12 3z"],
    lock: ["M7 11V8a5 5 0 0 1 10 0v3", "M5 11h14v10H5z"],
    chevron: ["M9 6l6 6-6 6"],
    copy: ["M9 9h11v11H9z", "M5 15H4V4h11v1"]
  };
  function icon(name, cls) {
    var s = svg("svg", { viewBox: "0 0 24 24", width: 18, height: 18, fill: "none", stroke: "currentColor", "stroke-width": 1.8, "stroke-linecap": "round", "stroke-linejoin": "round", "aria-hidden": "true", focusable: "false", class: "icon" + (cls ? " " + cls : "") });
    (ICONS[name] || []).forEach(function (d) { s.appendChild(svg("path", { d: d })); });
    return s;
  }

  function copyText(text, button, label) {
    var done = function (ok) {
      button.textContent = ok ? "Copied" : "Select the text and copy it";
      announce(ok ? "Copied." : "Copying is not available. Select the text and copy it.");
      setTimeout(function () { button.textContent = label; }, 2500);
    };
    if (navigator.clipboard && navigator.clipboard.writeText) navigator.clipboard.writeText(text).then(function () { done(true); }, function () { done(false); });
    else done(false);
  }

  // codeBlock is a block of text to copy: a policy, the lines of a config file.
  function codeBlock(id, label, text, copyLabel, copyId) {
    var pre = h("pre", { class: "code", id: id, tabindex: "0", "aria-label": label, text: text });
    var btn = h("button", { type: "button", class: "btn small", id: copyId || id + "-copy", text: copyLabel || "Copy" });
    btn.addEventListener("click", function () { copyText(text, btn, copyLabel || "Copy"); });
    return h("div", { class: "codebox" }, h("div", { class: "codehead" }, h("span", { class: "hint", text: label }), btn), pre);
  }

  /* ------------------------------------------------------------------ state */

  var S = {
    state: null, stateSeq: 0, stateApplied: 0, currency: "EUR", dead: false,
    tree: null, treeErr: null, treeLoading: false, treeSeq: 0,
    route: parseRoute(""), routeKey: "",
    findings: { data: null, err: null, loading: false },
    gaps: { data: null, err: null, loading: false },
    compare: { data: null, err: null, loading: false, seq: 0 }, // GET /api/compare: the AWS resources on EU clouds
    compareAcct: {},   // account id -> {data, err, loading} of GET /api/compare?account=
    billed: {},        // account id -> {data, err, loading} of GET /api/billed?account= (CostMap Pro)
    eurTotals: null,   // totals of the view in EUR, for the one number of a summary when the accounts do not share a currency
    detail: { id: "", data: null, err: null, hist: null, histErr: null, seq: 0 },
    ai: { id: "" },    // the AI review of the open resource: preview, answer, stored example
    hist: {},          // account id -> {data, err, loading} of the account history (overview)
    nav: {},           // category key -> false when its group in the navigation is closed
    list: { sort: "cost", dir: "" },
    lastStatus: {},    // account id -> status of its last scan in this session ("done", "failed", "cancelled")
    scan: { accounts: {}, order: [], running: false, finished: "", outcome: "", lost: false, started: false },
    advisor: { preview: null, previewErr: null, loading: false, include: false, asking: false, advice: null, err: null },
    add: { policy: null, policyErr: null, policyLoading: false, added: null },
    demoBlocked: ""    // static demo: the part of Settings that shows the demo message after a change was tried
  };

  function accountsOf() { return (S.state && S.state.accounts) || []; }
  function accountById(id) { return accountsOf().filter(function (a) { return a.id === id; })[0] || null; }
  function hasScan() { return accountsOf().some(function (a) { return validTime(a.last_scan) !== null; }); }
  function anyScanning() { return S.scan.running || accountsOf().some(function (a) { return a.scanning; }); }

  function sessionLost() {
    if (S.dead) return;
    S.dead = true;
    if (S.es) { S.es.close(); S.es = null; }
    replace($("main"), h("div", { class: "empty", role: "alert" },
      h("strong", { text: NOT_SIGNED_IN }),
      h("p", { text: SESSION_LOST })));
  }

  function showBanner(text) {
    var b = $("banner");
    if (STATIC) b.className = "banner";
    b.textContent = text || "";
    b.hidden = !text;
  }

  /* ------------------------------------------------------------------ the static demo of the website */

  // earlyAccess is the link every demo message ends with.
  function earlyAccess(cls) { return h("a", { class: cls || null, href: EARLY_ACCESS_HREF, text: EARLY_ACCESS }); }

  // ---- editions. The open edition (built from the public source) connects one cloud account and has no AI
  // Advisor and no licence keys; CostMap Pro, the official build, has them. GET /api/state says which one runs
  // ("edition"). In the open edition the paid parts are shown as available in CostMap Pro, never as buttons that fail.
  // The static demo of the website keeps its own texts.
  function isOpen() { return !STATIC && !!(S.state && S.state.edition === OPEN_EDITION); }
  function proLink(id) { return h("a", { href: PRO_URL, id: id || null, target: "_blank", rel: "noopener noreferrer", text: PRO_TEXT }); }
  // limitAction is what follows limitLine in a message of the account limit: where more accounts come from.
  function limitAction() { return isOpen() ? " " + PRO_URL : " Enter a licence key in Settings."; }

  // demoNotice is what the static demo shows where the local page would change something: the sentence and the
  // link, in place of the result.
  function demoNotice(id) {
    return h("p", { class: "notice info demo-note", id: id || null, role: "status" }, DEMO_TEXT + " ", earlyAccess());
  }

  // demoCta stands where the last step of a flow has its button in the local page.
  function demoCta() {
    return h("div", { class: "notice info demo-cta", role: "note" }, h("span", { text: DEMO_TEXT }), earlyAccess("btn primary small"));
  }

  // showDemoBanner answers a button of the header or of a page that would start something (Rescan) with the
  // demo message, under the header.
  function showDemoBanner() {
    var b = $("banner");
    replace(b, DEMO_TEXT + " ", earlyAccess());
    b.className = "banner info";
    b.hidden = false;
    if (b.getBoundingClientRect().top < 0) window.scrollTo(0, 0);
  }

  // demoIndex loads data/index.json once: the file names of the answers about resources and accounts, and the time
  // the demo was made.
  function demoIndex() {
    if (!DEMO.loading) {
      DEMO.loading = fetch("data/index.json", { headers: { Accept: "application/json" }, credentials: "same-origin" }).then(function (res) {
        if (!res.ok) throw new Error("The demo data could not be loaded.");
        return res.json();
      }).then(function (ix) {
        DEMO.index = ix || {};
        var t = validTime(DEMO.index.made);
        if (t !== null) DEMO.made = t;
        return DEMO.index;
      });
    }
    return DEMO.loading;
  }

  // staticApi is api() of the static demo: a GET reads its file, a write is not sent and fails with the demo
  // message (the buttons that would write show that message themselves before it comes to this).
  function staticApi(method, path, body) {
    return demoIndex().then(function (index) {
      var plan = requestPlan(MODE, method, path, body, index);
      var err;
      if (plan.blocked) { err = new Error(DEMO_TEXT); err.code = "demo"; throw err; }
      if (plan.missing) {
        err = new Error(/^\/api\/(resource|history)\?id=/.test(path) ? "No such resource in the latest scans." : "The demo has no data for this.");
        err.code = "not_found"; err.status = 404; throw err;
      }
      return fetch(plan.url, plan.options).then(function (res) {
        if (!res.ok) { var e = new Error("The demo data could not be loaded (" + res.status + ")."); e.code = "failed"; e.status = res.status; throw e; }
        return res.json();
      }, function () {
        var e = new Error("The demo data could not be loaded. Check the connection and reload the page.");
        e.code = "network";
        throw e;
      });
    });
  }

  // startStatic prepares the frame of the static demo: the strip that says so on every page, and the export links
  // to the exported files.
  function startStatic() {
    document.body.classList.add("static-demo");
    var shell = document.querySelector(".shell");
    if (shell) shell.insertBefore(h("div", { class: "demo-strip", role: "note" }, h("span", { text: DEMO_STRIP }), " ", earlyAccess()), shell.firstChild);
    [["export-csv", "csv"], ["export-json", "json"], ["export-lines", "lines-json"]].forEach(function (x) { var a = $(x[0]); if (a) a.setAttribute("href", exportHref(MODE, x[1])); });
  }

  /* ------------------------------------------------------------------ loading */

  // loadState reads GET /api/state. An answer that arrives after the answer of a later request is dropped, so an
  // older state (for example "still scanning") never replaces a newer one.
  function loadState() {
    var seq = ++S.stateSeq;
    return api("GET", "/api/state").then(function (st) {
      if (seq < S.stateApplied) return S.state;
      S.stateApplied = seq;
      S.state = st || {};
      S.currency = displayCurrency(st);
      renderChrome();
      return st;
    });
  }

  function loadTree() {
    var seq = ++S.treeSeq;
    S.treeLoading = true;
    S.treeErr = null;
    return api("GET", "/api/view?currency=" + encodeURIComponent(currencyParam(S.currency))).then(function (tree) {
      if (seq !== S.treeSeq) return;
      S.tree = tree || { currency: S.currency, totals: {}, accounts: [] };
      loadEurTotals(S.tree);
    }, function (err) {
      if (seq !== S.treeSeq) return;
      S.treeErr = err;
    }).then(function () {
      if (seq !== S.treeSeq) return;
      S.treeLoading = false;
      renderChrome();
      if (S.route.page !== "resource" && S.route.page !== "add") renderPage();
    });
  }

  // loadCompare reads the comparison of the AWS resources with the EU clouds, for the overview of all accounts and
  // its own page. A late answer of an earlier currency is dropped.
  function loadCompare() {
    var seq = ++S.compare.seq;
    S.compare.loading = true;
    S.compare.err = null;
    return api("GET", "/api/compare?currency=" + encodeURIComponent(currencyParam(S.currency))).then(function (d) {
      if (seq !== S.compare.seq) return;
      S.compare.data = d || null;
    }, function (err) { if (seq === S.compare.seq) S.compare.err = err; }).then(function () {
      if (seq !== S.compare.seq) return;
      S.compare.loading = false;
      if (S.route.page === "compare" || (S.route.page === "overview" && !scopeAccount())) renderPage();
    });
  }

  // loadCompareAccount reads the comparison of one account, for the header of its overview.
  function loadCompareAccount(id) {
    var e = S.compareAcct[id] = S.compareAcct[id] || {};
    if (e.loading || e.data || e.err) return;
    e.loading = true;
    var cur = S.currency;
    api("GET", "/api/compare?account=" + encodeURIComponent(id) + "&currency=" + encodeURIComponent(currencyParam(cur))).then(function (d) { e.data = d; }, function (err) { e.err = err; }).then(function () {
      e.loading = false;
      if (cur === S.currency && S.route.page === "overview" && scopeAccount() === id) renderPage();
    });
  }

  // loadBilled reads "Billed vs estimate" of one account (CostMap Pro), for the card of its overview.
  function loadBilled(id) {
    var e = S.billed[id] = S.billed[id] || {};
    if (e.loading || e.data || e.err) return;
    e.loading = true;
    var cur = S.currency;
    api("GET", "/api/billed?account=" + encodeURIComponent(id) + "&currency=" + encodeURIComponent(currencyParam(cur))).then(function (d) { e.data = d; }, function (err) { e.err = err; }).then(function () {
      e.loading = false;
      if (cur === S.currency && S.route.page === "overview" && scopeAccount() === id) renderPage();
    });
  }

  // loadEurTotals reads the totals of the view in EUR when the accounts are shown in their own currencies and do
  // not share one: the one number of a summary is then that total, converted by the server and marked "≈". The
  // amounts per currency stay where they were, under "How this is calculated".
  function loadEurTotals(tree) {
    S.eurTotals = null;
    if (!tree || !mixedCurrencies(tree)) return Promise.resolve();
    var seq = S.treeSeq;
    return api("GET", "/api/view?currency=EUR").then(function (t) {
      if (seq !== S.treeSeq) return;
      S.eurTotals = (t && t.totals) || null;
      renderChrome();
      if (S.route.page === "overview") renderPage();
    }, function () { /* the summary then shows the amounts per currency */ });
  }

  function loadFindings() {
    S.findings.loading = true;
    S.findings.err = null;
    return api("GET", "/api/findings?currency=" + encodeURIComponent(currencyParam(S.currency))).then(function (d) {
      S.findings.data = d || { findings: [] };
    }, function (err) { S.findings.err = err; }).then(function () {
      S.findings.loading = false;
      if (S.route.page === "findings") renderPage();
    });
  }

  function loadGaps() {
    S.gaps.loading = true;
    S.gaps.err = null;
    return api("GET", "/api/gaps").then(function (d) { S.gaps.data = d || { gaps: [] }; }, function (err) { S.gaps.err = err; }).then(function () {
      S.gaps.loading = false;
      if (S.route.page === "notscanned") renderPage();
    });
  }

  // loadAccountHistory reads the estimate of an account in each stored scan, for the chart of its overview.
  function loadAccountHistory(id) {
    var e = S.hist[id] = S.hist[id] || {};
    if (e.loading || e.data || e.err) return;
    e.loading = true;
    api("GET", "/api/history?account=" + encodeURIComponent(id) + "&currency=" + encodeURIComponent(currencyParam(S.currency))).then(function (d) { e.data = d; }, function (err) { e.err = err; }).then(function () {
      e.loading = false;
      if (S.route.page === "overview") drawOverTime();
    });
  }

  function refreshAll() {
    return loadState().then(function () {
      S.findings.data = null; S.gaps.data = null; S.hist = {}; S.compare.data = null; S.compareAcct = {}; S.billed = {};
      var jobs = [loadTree()];
      if (S.route.page === "compare" || (S.route.page === "overview" && !scopeAccount())) jobs.push(loadCompare());
      if (S.route.page === "findings") jobs.push(loadFindings());
      if (S.route.page === "notscanned") jobs.push(loadGaps());
      if (S.route.page === "resource") openDetail(S.route.id, true);
      // The page of one provider holds a form the user may be filling in: it is not drawn again.
      if (S.route.page === "settings" || S.route.page === "advisor" || S.route.page === "scan" || (S.route.page === "add" && !S.route.provider)) renderPage();
      return Promise.all(jobs);
    }).catch(function (err) { if (!S.dead) showBanner(err.message); });
  }

  /* ------------------------------------------------------------------ the frame: rail, navigation, breadcrumb, header */

  // scopeAccount is the account whose navigation the second panel shows: the account of the page, or of the
  // resource that is open; "" for all accounts.
  function scopeAccount() {
    var r = S.route;
    if (r.acct) return r.acct;
    if (r.page === "resource") {
      var where = findResource(r.id);
      if (where) return where.account;
      var d = S.detail.data;
      if (d && S.detail.id === r.id && S.detail.hist && S.detail.hist.account_id) return S.detail.hist.account_id;
    }
    return "";
  }

  // findResource finds the row of a resource in the tree: its account, category and kind rows.
  function findResource(id) {
    var found = null;
    ((S.tree && S.tree.accounts) || []).forEach(function (a) {
      if (found) return;
      categoriesOf(a).forEach(function (c) {
        (c.children || []).forEach(function (k) {
          (k.children || []).forEach(function (n) { if (!found && n.kind === "resource" && n.resource === id) found = { account: a.id.slice(2), accountNode: a, category: c, kind: k, node: n }; });
        });
      });
      ((a.children || []).filter(function (c) { return c.kind === "notpriced"; })).forEach(function (g) {
        (g.children || []).forEach(function (n) { if (!found && n.resource === id) found = { account: a.id.slice(2), accountNode: a, notPriced: g, node: n }; });
      });
    });
    return found;
  }

  function renderChrome() {
    if (S.dead || !S.state) return;
    renderRail();
    renderSide();
    renderCrumbs();
    renderHeader();
  }

  function renderRail() {
    var list = clear($("rail-list"));
    var scope = scopeAccount();
    var pg = S.route.page;
    var global = pg === "add" || pg === "advisor" || pg === "settings";
    var home = h("a", { class: "rail-btn", href: "#/", title: "All accounts", "aria-label": "Home: all accounts" }, icon("home"), h("span", { class: "rail-word", text: "Home" }));
    if (!scope && !global) home.setAttribute("aria-current", "page");
    append(list, h("li", null, home));
    accountsOf().forEach(function (a) {
      var node = accountNode(S.tree, a.id);
      var health = accountHealth(a, node, S.lastStatus[a.id]);
      var label = initials(a.name || a.id) + ": " + (a.name || a.id) + ", " + providerLabel(a.provider) + ", " + healthWords(health) + (a.locked ? ", over the plan limit: not scanned" : "");
      var badge = h("a", { class: "acct-badge h-" + health + (a.locked ? " locked" : ""), href: href("overview", a.id), title: label, "aria-label": label },
        h("span", { class: "letters", text: initials(a.name || a.id) }),
        h("span", { class: "prov", text: providerBadge(a.provider) }),
        a.locked ? icon("lock", "lock") : null,
        h("span", { class: "health", "aria-hidden": "true" }));
      if (scope === a.id && !global) badge.setAttribute("aria-current", "page");
      append(list, h("li", null, badge));
    });
    var add = h("a", { class: "rail-btn add", href: "#/add", title: "Add an account", "aria-label": "Add an account" }, icon("plus"), h("span", { class: "rail-word", text: "Add" }));
    if (pg === "add") add.setAttribute("aria-current", "page");
    append(list, h("li", null, add));
    $("rail-advisor").removeAttribute("aria-current");
    $("rail-settings").removeAttribute("aria-current");
    if (pg === "advisor") $("rail-advisor").setAttribute("aria-current", "page");
    if (pg === "settings") $("rail-settings").setAttribute("aria-current", "page");
  }

  // navItem is one link of the navigation, with a count on the right and, for a kind, its amount under the label.
  function navItem(text, link, count, current, amount) {
    var a = h("a", { class: "nav-item", href: link },
      h("span", { class: "nav-label" }, h("span", { class: "nm", text: text }), amount ? h("span", { class: "nav-amt num", text: amount }) : null),
      count != null && count !== "" ? h("span", { class: "nav-count num", text: String(count) }) : null);
    if (current) a.setAttribute("aria-current", "page");
    return h("li", null, a);
  }

  // kindAmount is the one number a kind shows in the navigation: its estimate per month in whole units ("€885"), or
  // "up to €91" when it has nothing else. Upper bounds, cents and the "≈" of a converted amount stay on the list page.
  function kindAmount(k) {
    var plain = function (m) { return fmtWhole(m).replace(/^≈\u00a0/, ""); };
    if (k.monthly) return plain(k.monthly);
    if (k.up_to) return "up to " + plain(k.up_to);
    return "";
  }

  function navGroup(key, title, items, collapsible) {
    var open = S.nav[key] !== false;
    var listId = "nav-" + controlName(key);
    var ul = h("ul", { class: "nav-list", id: listId, hidden: collapsible && !open });
    append(ul, items);
    var head;
    if (collapsible) {
      head = h("button", { type: "button", class: "nav-head", "aria-expanded": String(open), "aria-controls": listId, on: { click: function () {
        S.nav[key] = S.nav[key] === false; head.setAttribute("aria-expanded", String(S.nav[key] !== false)); ul.hidden = S.nav[key] === false; } } },
        icon("chevron", "chev"), h("span", { text: title }));
    } else head = h("h2", { class: "nav-head static", text: title });
    return h("section", { class: "nav-group" }, head, ul);
  }

  // sidePill is the one number at the head of the navigation: the estimate per month in whole units, "≥" when it is
  // a lower bound, "≈" when it was converted. The whole statement (cents, each currency, upper bounds) is its title.
  function sidePill(parts, eur, upTo, atLeast, notPriced) {
    var m = summaryTotal(parts, eur);
    if (costUnknown(m, notPriced)) return h("span", { class: "pill est", title: plural(notPriced, "resource has", "resources have") + " no price" }, h("span", { class: "nb", text: "cost not known yet" }));
    var detail = "Estimate: " + summaryDetail(parts, upTo, atLeast);
    // "≥" says both that the amount is a lower bound and that it is not exact; a converted lower bound does not
    // carry "≈" as well (the title says it was converted).
    var text = m ? (atLeast ? "≥" + NB + fmtWhole({ micro: m.micro, currency: m.currency }) : fmtWhole(m)) : upTo && upTo.length ? "up to " + fmtWhole(upTo[0]) : "";
    if (m && atLeast && approx(m)) detail += " (converted to " + m.currency + " at the ECB reference rate)";
    if (!text) return null;
    return h("span", { class: "pill est", title: detail }, h("span", { class: "nb", text: text }), " / month");
  }

  function renderSide() {
    var side = clear($("side"));
    var scope = scopeAccount();
    var r = S.route;
    var tree = S.tree;
    var a = scope ? accountById(scope) : null;
    var node = scope ? accountNode(tree, scope) : null;
    var cur = function (page, params) {
      if (r.page !== page || (r.acct || "") !== scope) return false;
      if (page !== "list") return true;
      var p = r.params || {};
      // A kind stays the current item while its list is filtered by zone, state or a search.
      return (p.kind || "") === (params.kind || "") && !p.cat && (!!p.kind || !p.zone);
    };
    if (scope && a) {
      var pill = node ? sidePill(node.monthly ? [node.monthly] : [], null, node.up_to ? [node.up_to] : [], !!node.at_least, node.not_priced || 0) : null;
      append(side, h("div", { class: "side-head" },
        h("span", { class: "acct-badge static h-" + accountHealth(a, node, S.lastStatus[a.id]) }, h("span", { class: "letters", text: initials(a.name || a.id) }), h("span", { class: "health", "aria-hidden": "true" })),
        h("div", { class: "side-title" }, h("strong", { class: "nm", text: a.name || a.id }), h("span", { class: "hint", text: providerLabel(a.provider) + (a.cloud_id ? " · " + a.cloud_id : "") }),
          pill)));
      var c = navCounts(node);
      var items = [navItem("Overview", href("overview", scope), null, cur("overview")),
        navItem("Findings", href("findings", scope), c.findings, cur("findings")),
        navItem("Not priced", href("notpriced", scope), c.notPriced, cur("notpriced")),
        navItem("Not scanned", href("notscanned", scope), c.notScanned, cur("notscanned"))];
      if (c.unseen) items.push(navItem("Billed, no longer present", href("unseen", scope), c.unseen, cur("unseen")));
      items.push(navItem("Scan", href("scan", scope), a.scanning ? "scanning" : null, cur("scan")));
      append(side, navGroup("account", "Account", items, false));
      categoriesOf(node).forEach(function (cat) {
        append(side, navGroup(categoryKey(cat.id), cat.label, (cat.children || []).map(function (k) {
          return navItem(k.label, href("list", scope, { kind: kindKey(k.id) }), k.count || 0, cur("list", { kind: kindKey(k.id) }), kindAmount(k));
        }), true));
      });
      return;
    }
    var t = (tree && tree.totals) || {};
    var months = totalParts(t, "monthly");
    append(side, h("div", { class: "side-head" },
      h("span", { class: "acct-badge static home" }, icon("home")),
      h("div", { class: "side-title" }, h("strong", { text: "All accounts" }), h("span", { class: "hint", text: plural(accountsOf().length, "account", "accounts") + " connected" }),
        hasScan() && months.length ? sidePill(months, S.eurTotals && S.eurTotals.monthly, totalParts(t, "up_to"), !!t.at_least) : null)));
    var all = { findings: 0, notPriced: 0, notScanned: 0 };
    ((tree && tree.accounts) || []).forEach(function (an) { var c = navCounts(an); all.findings += c.findings; all.notPriced += c.notPriced; all.notScanned += c.notScanned; });
    append(side, navGroup("home", "Overview", [
      navItem("Overview", "#/", null, !scope && r.page === "overview"),
      navItem("Findings", "#/findings", all.findings, !scope && r.page === "findings"),
      navItem("Not priced", "#/notpriced", all.notPriced, !scope && r.page === "notpriced"),
      navItem("Not scanned", "#/notscanned", all.notScanned, !scope && r.page === "notscanned"),
      navItem("On EU clouds", "#/compare", null, !scope && r.page === "compare"),
      navItem("Scan", "#/scan", anyScanning() ? "scanning" : null, !scope && r.page === "scan")], false));
    ((tree && tree.groups) || []).forEach(function (cat) {
      append(side, navGroup(categoryKey(cat.id), cat.label, (cat.children || []).map(function (k) {
        return navItem(k.label, href("list", "", { kind: kindKey(k.id) }), k.count || 0, !scope && cur("list", { kind: kindKey(k.id) }), kindAmount(k));
      }), true));
    });
  }

  // crumbs is the trail of the page: account > category > kind > resource.
  function crumbsFor() {
    var r = S.route, scope = scopeAccount();
    var a = scope ? accountById(scope) : null;
    var out = [];
    var root = scope ? { text: (a && a.name) || scope, href: href("overview", scope) } : { text: "All accounts", href: "#/" };
    switch (r.page) {
      case "add": return [{ text: "Add an account", href: "#/add" }].concat(r.provider ? [{ text: r.provider === "demo" ? "Demo data" : providerLabel(r.provider) }] : []);
      case "advisor": return [{ text: "Advisor" }];
      case "settings": return [{ text: "Settings" }];
    }
    out.push(root);
    var names = { compare: "On EU clouds", findings: "Findings", notpriced: "Not priced", notscanned: "Not scanned", unseen: "Billed, no longer present", scan: "Scan" };
    if (names[r.page]) out.push({ text: names[r.page] });
    if (r.page === "list") {
      var info = listInfo(scope, r.params || {});
      if (info.category) out.push({ text: info.category, href: info.kind ? href("list", scope, { cat: info.catKey }) : null });
      if (info.kind) out.push({ text: info.kind });
      if (!info.category && !info.kind) out.push({ text: "Resources" });
      if (r.params.zone) out.push({ text: r.params.zone });
    }
    if (r.page === "resource") {
      var where = findResource(r.id);
      var d = S.detail.id === r.id ? S.detail.data : null;
      if (where && where.category) {
        out.push({ text: where.category.label, href: href("list", scope, { cat: categoryKey(where.category.id) }) });
        out.push({ text: where.kind.label, href: href("list", scope, { kind: kindKey(where.kind.id) }) });
      } else if (where && where.notPriced) out.push({ text: "Not priced", href: href("notpriced", scope) });
      out.push({ text: (d && d.resource && (d.resource.name || d.resource.short_id)) || (where && where.node.label) || "Resource" });
    }
    return out;
  }

  function renderCrumbs() {
    var ol = h("ol");
    var items = crumbsFor();
    items.forEach(function (c, i) {
      var last = i === items.length - 1;
      append(ol, h("li", null, !last && c.href ? h("a", { href: c.href, text: c.text }) : h("span", { "aria-current": last ? "page" : null, text: c.text })));
    });
    replace($("crumbs"), ol);
    document.title = items[items.length - 1].text + " · CostMap" + (STATIC ? " demo" : "");
  }

  function renderHeader() {
    ["EUR", "USD", "native"].forEach(function (c) { $("cur-" + c.toLowerCase()).setAttribute("aria-pressed", String(S.currency === c)); });
    var scope = scopeAccount();
    var a = scope ? accountById(scope) : null;
    var when = a ? a.last_scan : S.tree ? S.tree.scan_time : "";
    var ago = fmtAgo(when, now());
    var el = $("scanned");
    if (STATIC) {
      // A static page cannot say how long ago a scan was: it names the made-up scan by its date.
      el.textContent = "Demo data, made up" + (fmtDate(when) ? " · " + fmtDate(when) : "");
      if (validTime(when) !== null) el.title = "Made-up scan of " + fmtDateTime(when); else el.removeAttribute("title");
      $("rescan").disabled = false;
      $("rescan").textContent = "Rescan";
      return;
    }
    el.textContent = anyScanning() ? "Scanning…" : ago ? "Scanned " + ago : "";
    if (validTime(when) !== null) el.title = fmtDateTime(when); else el.removeAttribute("title");
    $("rescan").disabled = accountsOf().length === 0 || anyScanning();
    $("rescan").textContent = hasScan() ? "Rescan" : "Scan";
  }

  // dropAmounts forgets every loaded amount, so that each page reads it again in the new currency.
  function dropAmounts() {
    S.findings.data = null; S.hist = {}; S.compare.data = null; S.compareAcct = {}; S.billed = {};
  }

  function setCurrency(c) {
    if (c === S.currency || !S.state) return;
    var settings = Object.assign({}, S.state.settings || {}, { currency: c });
    // The static demo saves nothing: there the switch only changes what is shown.
    (STATIC ? Promise.resolve(settings) : api("PUT", "/api/settings", settings)).then(function (saved) {
      S.state.settings = saved || settings;
      S.state.currency = c;
      S.currency = c;
      showBanner("");
      dropAmounts();
      renderHeader();
      loadTree();
      if (S.route.page === "compare" || (S.route.page === "overview" && !scopeAccount())) loadCompare();
      if (S.route.page === "findings") loadFindings();
      if (S.route.page === "settings") renderPage();
      if (S.route.page === "resource") openDetail(S.route.id, true);
      announce("Amounts are now shown in " + currencyWords(c) + ".");
    }, function (err) { showBanner("Could not change the currency: " + err.message); });
  }

  // startScan starts a scan of the given accounts (all without ids) and shows its progress: on the Scan page of
  // the one account, or on the Scan page of all.
  function startScan(ids) {
    if (STATIC) { showDemoBanner(); return Promise.resolve(); }
    S.scan.accounts = {}; S.scan.order = []; S.scan.finished = ""; S.scan.outcome = ""; S.scan.started = true;
    var target = ids && ids.length === 1 ? href("scan", ids[0]) : "#/scan";
    return api("POST", "/api/scan", ids && ids.length ? { account_ids: ids } : {}).then(function () {
      S.scan.running = true;
      showBanner("");
      renderHeader();
      go(target);
    }, function (err) {
      if (err.code === "scan_running") { S.scan.running = true; go(target); return; }
      showBanner(err.code === "license_required" ? limitLine() + limitAction() : "Could not start the scan: " + err.message);
    });
  }

  function setDrawer(open) {
    document.body.classList.toggle("drawer-open", open);
    $("menu-btn").setAttribute("aria-expanded", String(open));
  }

  function wireHeader() {
    $("cur-eur").addEventListener("click", function () { setCurrency("EUR"); });
    $("cur-usd").addEventListener("click", function () { setCurrency("USD"); });
    $("cur-native").addEventListener("click", function () { setCurrency("native"); });
    // In an account, Rescan reads that account again; elsewhere every account.
    $("rescan").addEventListener("click", function () { var s = scopeAccount(); startScan(s ? [s] : null); });
    $("menu-btn").addEventListener("click", function () { setDrawer(!document.body.classList.contains("drawer-open")); });
    var btn = $("export-btn"), menu = $("export-menu");
    function setMenu(open) { menu.hidden = !open; btn.setAttribute("aria-expanded", String(open)); }
    btn.addEventListener("click", function () { setMenu(menu.hidden); });
    document.addEventListener("click", function (e) { if (!menu.hidden && !e.target.closest(".menu")) setMenu(false); });
    // The panel of "from ... on EU clouds" closes on a click elsewhere (Esc closes it with the other "i" panels).
    document.addEventListener("click", function (e) {
      var open = document.querySelectorAll("details.eu-from[open]");
      for (var i = 0; i < open.length; i++) if (!open[i].contains(e.target)) open[i].open = false;
    });
    menu.addEventListener("click", function (e) { if (e.target.closest("a")) setMenu(false); });
    document.addEventListener("keydown", function (e) {
      if (e.key !== "Escape") return;
      var open = document.querySelector("details.about[open]");
      if (open) { open.open = false; open.querySelector("summary").focus(); return; }
      if (!menu.hidden) { setMenu(false); btn.focus(); return; }
      if (document.body.classList.contains("drawer-open")) { setDrawer(false); $("menu-btn").focus(); }
    });
    var icons = document.querySelectorAll("[data-icon]");
    for (var i = 0; i < icons.length; i++) icons[i].appendChild(icon(icons[i].getAttribute("data-icon")));
    setInterval(function () { if (!S.dead) renderHeader(); }, 30000);
  }

  /* ------------------------------------------------------------------ routing */

  function go(hash) {
    if (location.hash === hash) route(); else location.hash = hash;
  }

  // setParams changes the query of the address without a new entry in the history and without drawing the page
  // again (the caller draws what changed), so that a reload keeps the filters.
  function setParams(params) {
    var r = S.route;
    var next = href(r.page, r.page === "resource" ? r.id : r.acct, params);
    r.params = params;
    S.routeKey = next;
    if (history.replaceState) history.replaceState(null, "", next);
  }

  function route() {
    if (S.dead || !S.state) return;
    var r = parseRoute(location.hash);
    // An account that is gone (removed, or a link from an older run) leads to the overview of all accounts.
    if (r.acct && !accountById(r.acct)) r = parseRoute("#/");
    if (!accountsOf().length && r.page === "overview" && !location.hash) r = parseRoute("#/add");
    var key = location.hash;
    var changed = key !== S.routeKey;
    var prev = S.route;
    S.route = r;
    S.routeKey = key;
    if (STATIC && changed) showBanner("");
    if (changed && (r.page !== "resource" || r.id !== prev.id)) closeReport();
    setDrawer(false);
    renderChrome();
    if (r.page === "findings" && !S.findings.data && !S.findings.loading) loadFindings();
    if (r.page === "notscanned" && !S.gaps.data && !S.gaps.loading) loadGaps();
    if ((r.page === "compare" || (r.page === "overview" && !r.acct)) && !S.compare.data && !S.compare.loading) loadCompare();
    if (r.page === "resource") openDetail(r.id, false);
    if (r.page === "advisor") enterAdvisor();
    renderPage();
    if (changed) { window.scrollTo(0, 0); var m = $("main"); if (m && document.activeElement && document.activeElement !== document.body && !$("drawer").contains(document.activeElement) && !$("crumbs").contains(document.activeElement)) m.focus({ preventScroll: true }); }
  }

  var PAGES = {};
  function renderPage() {
    if (S.dead || !S.state) return;
    (PAGES[S.route.page] || PAGES.overview)();
    renderCrumbs();
  }
  function appendOne(el, c) {
    if (c == null || c === false) return;
    if (Array.isArray(c)) { c.forEach(function (x) { appendOne(el, x); }); return; }
    el.appendChild(typeof c === "object" ? c : document.createTextNode(String(c)));
  }

  // append adds any number of children: elements, strings (as text), arrays of those; null and false are skipped.
  function append(el) {
    for (var i = 1; i < arguments.length; i++) appendOne(el, arguments[i]);
    return el;
  }

  // h builds an element. Text always goes in as text nodes; there is no way to pass HTML.
  function h(tag, attrs) {
    var el = document.createElement(tag);
    if (attrs) {
      Object.keys(attrs).forEach(function (k) {
        var v = attrs[k];
        if (v == null || v === false) return;
        if (k === "class") el.className = v;
        else if (k === "text") el.textContent = v;
        else if (k === "on") Object.keys(v).forEach(function (e) { el.addEventListener(e, v[e]); });
        else if (k === "value") el.value = v;
        else if (BOOL_PROPS[k]) el[k] = !!v;
        else el.setAttribute(k, v === true ? "" : String(v));
      });
    }
    for (var i = 2; i < arguments.length; i++) appendOne(el, arguments[i]);
    return el;
  }

  function clear(el) { while (el.firstChild) el.removeChild(el.firstChild); return el; }

  function replace(el) { clear(el); for (var i = 1; i < arguments.length; i++) appendOne(el, arguments[i]); return el; }

  function api(method, path, body) {
    if (STATIC) return staticApi(method, path, body);
    var plan = requestPlan(MODE, method, path, body, null);
    return fetch(plan.url, plan.options).then(function (res) {
      return res.text().then(function (text) {
        var data = null;
        try { data = text ? JSON.parse(text) : null; } catch (e) { data = null; }
        if (!res.ok) {
          var err = new Error(data && data.message ? String(data.message) : "The server answered " + res.status + ".");
          err.code = data && data.error ? String(data.error) : "failed";
          err.status = res.status;
          if (err.code === "unauthorized" || res.status === 401) sessionLost();
          throw err;
        }
        return data;
      });
    }, function () {
      var err = new Error("CostMap is not answering. Is it still running?");
      err.code = "network";
      throw err;
    });
  }

  // select builds a drop-down. Its name is made from its label unless extra gives an id or a name.
  function select(label, options, value, onChange, extra) {
    var el = h("select", { class: "input", name: controlName(label), "aria-label": label, on: { change: function () { onChange(el.value); } } });
    options.forEach(function (o) { el.appendChild(h("option", { value: o[0], text: o[1] })); });
    el.value = value || "";
    if (extra) Object.keys(extra).forEach(function (k) { el.setAttribute(k, extra[k]); });
    return el;
  }

  // confirmButton asks a second time, in place, before a destructive action.
  function confirmButton(label, question, confirmLabel, action) {
    var box = h("span", { class: "btnrow" });
    function idle() {
      replace(box, h("button", { type: "button", class: "btn small danger", text: label, on: { click: ask } }));
    }
    function ask() {
      var yes = h("button", { type: "button", class: "btn small danger", text: confirmLabel, on: { click: function () { idle(); action(); } } });
      replace(box, h("span", { class: "hint", text: question }), yes, h("button", { type: "button", class: "btn small", text: "Keep", on: { click: idle } }));
      yes.focus();
    }
    idle();
    return box;
  }
  /* ------------------------------------------------------------------ charts (SVG drawn here, no library) */

  var chartSeq = 0;

  // hatch adds the pattern that marks an upper bound to an SVG and returns its reference. Upper bounds are
  // hatched and outlined so they never read as part of a total, also without colour.
  function hatch(s) {
    var id = "hatch-" + (++chartSeq);
    s.appendChild(svg("defs", null, svg("pattern", { id: id, width: 6, height: 6, patternUnits: "userSpaceOnUse", patternTransform: "rotate(45)" },
      svg("rect", { width: 6, height: 6, class: "hatch-bg" }), svg("line", { x1: 0, y1: 0, x2: 0, y2: 6, class: "hatch-line" }))));
    return "url(#" + id + ")";
  }

  // barSvg is the bar of one row of a bar list: its length is the amount against the largest amount of the list.
  // The amount itself stands as text beside it; the bar is decoration for the eye and hidden from screen readers.
  function barSvg(micro, max, kind, track) {
    var s = svg("svg", { class: "barsvg", width: "100%", height: 12, "aria-hidden": "true", focusable: "false" });
    // A track behind the bar where the scale is a whole (the estimate), so that a short bar reads as a part of it.
    if (track) s.appendChild(svg("rect", { x: 0, y: 1, height: 10, width: "100%", rx: 3, class: "scale-track" }));
    var share = max > 0 && micro > 0 ? Math.max(micro / max, 0.004) : 0;
    if (!share) return s;
    if (kind === "bound") {
      var rect = svg("rect", { x: 0, y: 1, height: 10, width: (share * 100).toFixed(3) + "%", rx: 0, class: "bar-fill" });
      rect.style.fill = hatch(s); // through the CSSOM: the stylesheet colours every other bar
      s.appendChild(rect);
      return s;
    }
    return barMark(s, share, 1, 10, "bar-fill");
  }

  // barMark draws a bar of a share of the width of its SVG: rounded at its end (the data end), square at the
  // baseline. The square part covers the rounded start where the bar is longer than its corners.
  function barMark(s, share, y, height, cls) {
    var w = (share * 100).toFixed(3) + "%";
    var r = Math.min(4, height / 2);
    s.appendChild(svg("rect", { x: 0, y: y, height: height, width: w, rx: r, class: cls }));
    s.appendChild(svg("rect", { x: 0, y: y, height: height, width: (share * 50).toFixed(3) + "%", class: cls + " bar-base" }));
    return s;
  }

  // barList draws a list of named amounts as bars, each row a link into the matching list. The text of every row
  // (name, amount, what is added to it) is its own text alternative: the numbers are read, not guessed from bars.
  // items: {label, sub, money, upTo, notPriced, href, kind ("own", "attached", "bound"), note}.
  function barList(items, opt) {
    opt = opt || {};
    var max = opt.max || 0;
    items.forEach(function (it) { if (it.money && it.money.micro > max) max = it.money.micro; });
    var ul = h("ul", { class: "bars" + (opt.cls ? " " + opt.cls : ""), "aria-label": opt.label || null });
    items.forEach(function (it) {
      var amount = it.money ? (it.kind === "bound" ? "up to " : "") + fmtMoney(it.money) : it.upTo ? "up to " + fmtMoney(it.upTo) : it.zeroText || "—";
      var extras = [];
      if (it.money && it.upTo) extras.push("+ up to " + fmtMoney(it.upTo));
      if (it.notPriced > 0) extras.push("+ " + fmtNumber(it.notPriced, 0) + " not priced");
      var inner = [h("span", { class: "bar-name" }, h("span", { class: "nm", text: it.label }), it.sub ? h("span", { class: "sub", text: it.sub }) : null),
        h("span", { class: "bar-track" }, barSvg(it.money ? it.money.micro : 0, max, it.kind, !!opt.track)),
        h("span", { class: "bar-amt" }, h("span", { class: "num amt", text: amount }), extras.map(function (x) { return h("span", { class: "num more", text: x }); }))];
      var row = it.href ? h("a", { class: "bar-row", href: it.href }, inner) : h("div", { class: "bar-row" }, inner);
      append(ul, h("li", { class: it.kind ? "k-" + it.kind : null }, row));
    });
    return ul;
  }

  function chartCard(title, hint, body, more) {
    return h("section", { class: "card chart" }, h("div", { class: "card-head" }, h("h2", { text: title }), more || null), hint ? h("p", { class: "hint", text: hint }) : null, body);
  }

  // donutChart draws one whole split into parts as a ring, the whole in its centre, with its legend beside it
  // (under it on a narrow page). The legend is the text of the chart: one row per part with its swatch, name,
  // amount and share, in the order of the slices (clockwise from the top). Hovering or focusing a row or a slice
  // highlights both. Only amounts that are in the whole are slices; what is not in it (upper bounds, items without
  // a price) is said in words under the chart, never drawn as a slice. With fewer than two slices there is no
  // ring: the legend alone gives the single amount.
  // opt: {title, slices: [{money, slot, href, name}], rows: [{slice, slot, label, sub, href, nameHref, amount,
  // more, share}], centre: {top, amount, sub}, notes: [node]}.
  function donutChart(opt) {
    var root = h("div", { class: "donut" });
    var slices = opt.slices || [];
    var rows = opt.rows || [];
    var drawn = [];
    if (slices.length >= 2) {
      var SIZE = 184, C = SIZE / 2, R_OUT = 90, R_IN = 66;
      var arcs = donutArcs(slices.map(function (p) { return p.money.micro; }), 0.012);
      var shares = donutShares(slices.map(function (p) { return p.money.micro; }));
      var summary = slices.map(function (p, i) { return p.name + " " + fmtMoney(p.money) + ", " + shares[i]; }).join("; ");
      var s = svg("svg", { class: "donut-svg", width: SIZE, height: SIZE, viewBox: "0 0 " + SIZE + " " + SIZE, role: "img",
        "aria-label": opt.title + ": " + summary + ". The numbers are in the list " + "beside the chart." });
      slices.forEach(function (p, i) {
        if (!arcs[i]) return;
        var path = svg("path", { d: arcPath(C, C, R_IN, R_OUT, arcs[i][0], arcs[i][1], 2), class: "slice c" + p.slot });
        path.appendChild(svg("title", null, p.name + ": " + fmtMoney(p.money) + ", " + shares[i]));
        // A slice is a link for the pointer only: its legend row is the same link for the keyboard and for
        // screen readers, so the page has one tab stop per part.
        var el = p.href ? svg("a", { href: p.href, tabindex: "-1", class: "slice-link" }, path) : path;
        el.setAttribute("data-slice", String(i));
        drawn.push(el);
        s.appendChild(el);
      });
      var c = opt.centre || {};
      var amt = c.amount || "";
      append(root, h("div", { class: "donut-fig" }, s,
        h("div", { class: "donut-centre", "aria-hidden": "true" }, c.top ? h("span", { class: "dc-top", text: c.top }) : null,
          h("span", { class: "dc-amt" + (amt.length > 12 ? " long" : ""), text: amt }), c.sub ? h("span", { class: "dc-sub", text: c.sub }) : null)));
    } else {
      root.classList.add("single");
    }
    var ul = h("ul", { class: "donut-legend", "aria-label": opt.title });
    var lis = [];
    rows.forEach(function (r) {
      var sw = h("span", { class: "swatch " + (r.slot == null ? "none" : "c" + r.slot), "aria-hidden": "true" });
      var name = r.nameHref ? h("a", { class: "nm", href: r.nameHref, text: r.label }) : h("span", { class: "nm", text: r.label });
      var inner = [sw, h("span", { class: "dl-name" }, name, r.sub ? h("span", { class: "sub", text: r.sub }) : null),
        h("span", { class: "dl-amt" }, h("span", { class: "num amt", text: r.amount }), (r.more || []).map(function (x) { return h("span", { class: "num more", text: x }); })),
        h("span", { class: "num dl-share", text: r.share || "" })];
      var row = r.href ? h("a", { class: "dl-row", href: r.href }, inner) : h("div", { class: "dl-row" }, inner);
      var li = h("li", null, row);
      if (r.slice != null && slices.length >= 2) li.setAttribute("data-slice", String(r.slice));
      lis.push(li);
      ul.appendChild(li);
    });
    append(root, ul);
    if (opt.notes && opt.notes.length) append(root, h("div", { class: "donut-notes" }, opt.notes));
    // Highlight one part: its slice and its row; the others step back.
    var hi = function (i) {
      root.classList.toggle("has-hi", i != null);
      drawn.concat(lis).forEach(function (el) { el.classList.toggle("hi", i != null && el.getAttribute("data-slice") === i); });
    };
    drawn.concat(lis).forEach(function (el) {
      var i = el.getAttribute("data-slice");
      if (i == null) return;
      el.addEventListener("pointerenter", function () { hi(i); });
      el.addEventListener("pointerleave", function () { hi(null); });
      el.addEventListener("focusin", function () { hi(i); });
      el.addEventListener("focusout", function () { hi(null); });
    });
    return root;
  }

  // categoryDonut is the chart "Cost by category" of an overview: the categories in the order of the tree, each
  // in its fixed colour, the estimate in the centre. The page adds nothing up: the shares are of the amounts the
  // server sent, the whole is its total.
  function categoryDonut(cats, total, atLeast, upTo, notPriced, scope) {
    var withAmount = cats.filter(function (c) { return c.monthly && c.monthly.micro > 0; });
    var shares = donutShares(withAmount.map(function (c) { return c.monthly.micro; }));
    var slices = withAmount.map(function (c) {
      var key = categoryKey(c.id);
      return { money: c.monthly, slot: typeof ownValue(CATEGORY_SLOT, key) === "number" ? CATEGORY_SLOT[key] : 0, href: href("list", scope, { cat: key }), name: c.label };
    });
    var rows = cats.map(function (c) {
      var key = categoryKey(c.id);
      var i = withAmount.indexOf(c);
      var more = [];
      if (c.monthly && c.up_to) more.push("+ up to " + fmtMoney(c.up_to));
      if (c.not_priced > 0) more.push("+ " + fmtNumber(c.not_priced, 0) + " not priced");
      return { slice: i >= 0 ? i : null, slot: i >= 0 ? slices[i].slot : null, label: c.label, sub: plural(c.count || 0, "resource", "resources"),
        href: href("list", scope, { cat: key }), amount: c.monthly ? fmtMoney(c.monthly) : c.up_to ? "up to " + fmtMoney(c.up_to) : "—", more: more, share: i >= 0 ? shares[i] : "" };
    });
    var notes = [];
    if (upTo.length) notes.push(h("p", { class: "hint" }, h("span", { class: "nb" }, "+ up to ", h("span", { class: "num", text: fmtMoneyList(upTo) })), " upper bound, not in the total"));
    if (notPriced > 0) notes.push(h("p", { class: "hint" }, h("a", { href: href("notpriced", scope), text: plural(notPriced, "resource", "resources") + " not priced" }), ", not in the total"));
    return donutChart({ title: "Cost by category", slices: slices, rows: rows, notes: notes,
      centre: { top: atLeast ? "at least" : "", amount: total ? fmtMoney(total) : "", sub: "per month" } });
  }

  // The charts over time are drawn when their box has its width, and again when the window changes size.
  var timeCharts = [];

  function overTimeBox(key, title, getHist, empty) {
    var host = h("div", { class: "timechart", "data-chart": key });
    timeCharts.push({ host: host, get: getHist, title: title, empty: empty });
    return host;
  }

  // laterCharts are the other charts that need the width of their box: drawn with the charts over time.
  var laterCharts = [];
  function later(host, draw) { laterCharts.push({ host: host, draw: draw }); return host; }

  function drawOverTime() {
    laterCharts = laterCharts.filter(function (c) { return document.contains(c.host); });
    laterCharts.forEach(function (c) { c.draw(c.host); });
    timeCharts = timeCharts.filter(function (c) { return document.contains(c.host); });
    timeCharts.forEach(function (c) {
      var st = c.get();
      if (!st || st.loading || (!st.data && !st.err)) { replace(c.host, h("p", { class: "muted", role: "status", text: "Reading earlier scans…" })); return; }
      if (st.err) { replace(c.host, h("p", { class: "notice err", text: "Could not read the earlier scans: " + st.err.message })); return; }
      var hv = historyView(st.data);
      if (hv.points.length < 2) { replace(c.host, h("p", { class: "empty-chart", text: c.empty || ONE_SCAN })); return; }
      lineChart(c.host, hv, c.title);
    });
  }

  // lineChart draws the estimate of each stored scan as a step line: an estimate holds until the next scan. One
  // series, one axis, starting at zero. The dates are under it, the newest amount at its end, every point has a
  // tooltip, and the numbers are in a table under the chart (and in the report).
  function lineChart(host, hv, title) {
    clear(host);
    var W = Math.max(260, Math.floor(host.clientWidth || 600)), H = 190;
    var m = { l: 64, r: 18, t: 14, b: 30 };
    var pts = hv.points, cur = hv.currency;
    var max = 0;
    pts.forEach(function (p) { if (p.micro > max) max = p.micro; });
    var sc = niceScale(max);
    var t0 = pts[0].t, t1 = pts[pts.length - 1].t;
    var x = function (t) { return m.l + (t1 === t0 ? 0 : (t - t0) / (t1 - t0)) * (W - m.l - m.r); };
    var y = function (v) { return m.t + (1 - v / sc.top) * (H - m.t - m.b); };
    var first = pts[0], last = pts[pts.length - 1];
    var s = svg("svg", { class: "line-chart", width: W, height: H, viewBox: "0 0 " + W + " " + H, role: "img",
      "aria-label": title + ": " + plural(pts.length, "scan", "scans") + ", " + fmtMoney(first.money) + " on " + fmtDate(first.time) + ", " + fmtMoney(last.money) + " on " + fmtDate(last.time) + ". The numbers are in the table below." });
    for (var v = 0; v <= sc.top + 1; v += sc.step) {
      s.appendChild(svg("line", { x1: m.l, x2: W - m.r, y1: y(v), y2: y(v), class: v === 0 ? "axis" : "grid" }));
      s.appendChild(svg("text", { x: m.l - 8, y: y(v) + 4, class: "tick", "text-anchor": "end" }, fmtAxis(v, cur)));
    }
    // Dates under the axis: every point while there is room, else the first, the last and what fits between.
    var lastX = -1e9;
    pts.forEach(function (p, i) {
      var px = x(p.t);
      var edge = i === 0 || i === pts.length - 1;
      if (!edge && (px - lastX < 56 || x(t1) - px < 56)) return;
      s.appendChild(svg("text", { x: px, y: H - 8, class: "tick", "text-anchor": i === 0 ? "start" : i === pts.length - 1 ? "end" : "middle" }, fmtDay(p.time)));
      lastX = px;
    });
    var d = "";
    pts.forEach(function (p, i) {
      var px = x(p.t).toFixed(1), py = y(p.micro).toFixed(1);
      d += i === 0 ? "M" + px + " " + py : "H" + px + "V" + py;
    });
    s.appendChild(svg("path", { d: d, class: "series" }));
    var tip = h("div", { class: "tip", hidden: true, role: "presentation" });
    pts.forEach(function (p, i) {
      var c = svg("circle", { cx: x(p.t), cy: y(p.micro), r: i === pts.length - 1 ? 5 : 4, class: "dot" });
      s.appendChild(c);
      var hit = svg("circle", { cx: x(p.t), cy: y(p.micro), r: 12, class: "hit" });
      hit.addEventListener("mouseenter", function () {
        tip.textContent = fmtDate(p.time) + ": " + (p.atLeast ? "at least " : "") + fmtMoney(p.money) + (p.upTo ? " + up to " + fmtMoney(p.upTo) : "");
        tip.hidden = false;
        var left = Math.min(Math.max(x(p.t) - 80, 0), W - 170);
        tip.style.left = left + "px";
        tip.style.top = Math.max(y(p.micro) - 44, 0) + "px";
      });
      hit.addEventListener("mouseleave", function () { tip.hidden = true; });
      s.appendChild(hit);
    });
    // The newest amount at the end of the line: above the last step, or under it where the top of the chart is
    // too close, never across it.
    var lx = x(last.t), prev = pts[pts.length - 2];
    var hi = Math.min(y(last.micro), y(prev.micro)), lo = Math.max(y(last.micro), y(prev.micro));
    s.appendChild(svg("text", { x: lx - 8, y: hi - 8 < m.t + 10 ? lo + 18 : hi - 8, class: "endlabel", "text-anchor": "end" }, fmtMoney(last.money)));
    var rows = pts.map(function (p) {
      return h("tr", null, h("td", { text: fmtDateTime(p.time) }), h("td", { class: "r num", text: (p.atLeast ? "at least " : "") + fmtMoney(p.money) }), h("td", { class: "r num", text: p.upTo ? "up to " + fmtMoney(p.upTo) : "" }));
    });
    append(host, h("div", { class: "plot" }, s, tip),
      h("details", { class: "numbers" }, h("summary", { text: "Show the numbers" }),
        h("table", { class: "table compact" }, h("thead", null, h("tr", null, h("th", { scope: "col", text: "Scan" }), h("th", { scope: "col", class: "r", text: "Estimate per month" }), h("th", { scope: "col", class: "r", text: "Upper bounds, not in the estimate" }))), h("tbody", null, rows))));
  }

  // meter is one measured share (CPU) against 100%, with its value as text.
  function meter(label, pct, note) {
    var v = Math.max(0, Math.min(100, pct));
    var s = svg("svg", { class: "meter-bar", width: "100%", height: 10, "aria-hidden": "true", focusable: "false" },
      svg("rect", { x: 0, y: 0, width: "100%", height: 10, rx: 5, class: "meter-track" }),
      v > 0 ? svg("rect", { x: 0, y: 0, width: Math.max(v, 1.5).toFixed(2) + "%", height: 10, rx: 5, class: "meter-fill" }) : null);
    return h("li", { class: "meter" }, h("span", { class: "nm", text: label }), h("span", { class: "bar-track" }, s), h("span", { class: "num amt", text: fmtNumber(pct, 1) + "%" }), note ? h("span", { class: "hint", text: note }) : null);
  }

  /* ------------------------------------------------------------------ overview */

  function fxLine(t) {
    if (!t || !t.fx_rate) return null;
    var text = "1 EUR = " + t.fx_rate.toFixed(4) + " USD, ECB reference rate" + (t.fx_date ? " of " + t.fx_date : "");
    if (STATIC) return h("span", { class: "fx", text: text + ", fixed when this demo was made." });
    var d = t.fx_date ? Date.parse(t.fx_date + "T00:00:00Z") : NaN;
    var old = !isNaN(d) && now() - d > 7 * 86400000;
    if (old) return h("span", { class: "fx stale", text: text + ". This rate is older than 7 days." });
    if (t.fx_stale) return h("span", { class: "fx stale", text: text + ". A newer rate could not be fetched." });
    return h("span", { class: "fx", text: text + "." });
  }

  function chipLink(text, link, cls) { return h("a", { class: "chip" + (cls ? " " + cls : ""), href: link, text: text }); }

  // headline is the estimate of an overview: one number in whole units ("at least" in front when it is a lower
  // bound), "per month", and one short line. With accounts in different currencies that one number is their total
  // in EUR (eur), marked "≈"; the amounts per currency, with cents, and the upper bounds are under "How this is
  // calculated" (howCalculated) and in the title.
  // costUnknown tells that a summary has no usable number: nothing priced, or less than one unit while resources are
  // not priced (the price list could not be read, for example). "<€1" would then read as a real, tiny bill.
  function costUnknown(m, notPriced) {
    if (!(notPriced > 0)) return false;
    return !m || typeof m.micro !== "number" || Math.abs(m.micro) < 1e6;
  }

  function headline(months, upTo, atLeast, eur, notPriced, notPricedHref) {
    var m = summaryTotal(months, eur);
    if (costUnknown(m, notPriced)) {
      return h("div", { class: "tile hero", id: "cost-unknown" }, h("span", { class: "tile-label", text: "Estimated run rate" }),
        h("p", { class: "total" }, h("span", { class: "num", text: "Not known yet" })),
        h("p", { class: "tile-sub" }, plural(notPriced, "resource has", "resources have") + " no price. ",
          notPricedHref ? h("a", { href: notPricedHref, text: "See why" }) : null));
    }
    var total = h("p", { class: "total", title: summaryDetail(months, upTo, atLeast) });
    if (atLeast) append(total, h("small", { text: "at least " }));
    append(total, h("span", { class: "nb" }, h("span", { class: "num", text: m ? fmtWhole(m) : upTo.length ? "up to " + fmtWhole(upTo[0]) : "—" })));
    append(total, h("small", { text: " per month" }));
    var sub = months.length > 1 && m ? "All accounts in EUR at the ECB rate, list prices" : upTo.length ? "List prices; upper bounds not included" : "List prices";
    return h("div", { class: "tile hero" }, h("span", { class: "tile-label", text: "Estimated run rate" }), total, h("p", { class: "tile-sub", text: sub }));
  }

  // howCalculated folds the other numbers of a summary: the estimate with cents and per currency, the upper bounds,
  // the billed amount, the possible saving, the number of resources. lines: [label, text].
  function howCalculated(lines) {
    var dl = h("dl", { class: "kv" });
    lines.forEach(function (l) { if (l && l[1]) append(dl, h("dt", { text: l[0] }), h("dd", { class: "nb-wrap", text: l[1] })); });
    return h("details", { class: "howcalc", id: "how-calc" }, h("summary", { text: "How this is calculated" }), dl);
  }

  // overviewNotes are the caveats of an overview, folded: what the estimate covers, the hours per month, the
  // exchange rate, the notes of the accounts and what no estimate covers. Each is said here once.
  function overviewNotes(notes, accountName, extra) {
    var notCovered = (notes || []).filter(function (n) { return n.indexOf(NOT_COVERED_PREFIX) === 0; })[0];
    var own = (notes || []).filter(function (n) {
      if (n.indexOf(NOT_COVERED_PREFIX) === 0) return false;
      if (!accountName) return true;
      // Notes of one account start with its name; notes of the whole view (the price date) stay.
      var i = n.indexOf(": ");
      var named = i > 0 && accountsOf().some(function (a) { return n.slice(0, i) === a.name; });
      return !named || n.slice(0, i) === accountName;
    });
    var box = h("details", { class: "card notes", id: "about-numbers" }, h("summary", null, h("h2", { text: "About these numbers" })), h("p", { text: SCOPE_NOTE }));
    append(box, extra);
    if (own.length) {
      var ul = h("ul", { class: "stack" });
      own.forEach(function (n) { ul.appendChild(h("li", { text: n })); });
      append(box, ul);
    }
    if (notCovered) append(box, h("p", { class: "hint", text: notCovered }));
    return box;
  }

  function pageHead(title, sub, actions) {
    return h("div", { class: "page-head" }, h("div", null, h("h1", { tabindex: "-1", id: "page-title", text: title }), sub ? h("p", { class: "hint", text: sub }) : null), actions || null);
  }

  function emptyState(title, text, action) {
    return h("div", { class: "empty card" }, h("strong", { text: title }), text ? h("p", { text: text }) : null, action || null);
  }

  // loadingOrError shows the state of the tree while it is not there; null once it is.
  function loadingOrError() {
    if (S.treeErr) return h("div", null, h("p", { class: "notice err", role: "alert", text: "Could not load the scan: " + S.treeErr.message }), h("p", null, h("button", { type: "button", class: "btn", text: "Try again", on: { click: loadTree } })));
    if (!S.tree) return h("div", { class: "skel-wrap", role: "status", "aria-label": "Loading" }, h("div", { class: "skel" }), h("div", { class: "skel" }), h("div", { class: "skel short" }));
    return null;
  }

  /* ------------------------------------------------------------------ on EU clouds */

  var EU_NAMES = { upcloud: "UpCloud", hetzner: "Hetzner", scaleway: "Scaleway", ovhcloud: "OVHcloud", exoscale: "Exoscale" };

  // callOffer is the short line under the button of the call: what comes with it (the answer's call.offer, else the
  // built-in text, so that an older answer still shows it).
  function callOffer(call) {
    return h("span", { class: "cta-offer", text: (call && call.offer) || CALL_OFFER });
  }

  // callToAction is the button of the comparison: a plain link to moveinfra.eu that the browser opens in a new tab.
  // Nothing is sent with it. It is shown with the comparison only.
  function callToAction(c, id) {
    var call = (c && c.call) || {};
    return h("div", { class: "cta" }, h("a", { class: "btn cta-btn", id: id || "call-btn", href: call.url || CALL_URL, target: "_blank", rel: "noopener noreferrer", text: call.text || CALL_TEXT }),
      h("span", { class: "hint", text: call.sub || CALL_SUB }), callOffer(call));
  }

  // compareBars draws the summary of the comparison: one row for the compared part of AWS and one per EU provider,
  // the low end of an estimate solid and the rest of a range lighter, the amount and the difference beside it.
  function compareBars(cv) {
    var ul = h("ul", { class: "bars eu-bars", "aria-label": "Per month: AWS and the EU clouds" });
    cv.rows.forEach(function (r) {
      var s = svg("svg", { class: "barsvg", width: "100%", height: 12, "aria-hidden": "true", focusable: "false" });
      var lo = r.low ? r.low.micro : 0, hi = r.high ? r.high.micro : lo;
      if (cv.max > 0 && hi > lo) s.appendChild(svg("rect", { x: 0, y: 1, height: 10, rx: 3, width: (Math.max(hi / cv.max, 0.004) * 100).toFixed(3) + "%", class: "bar-range" }));
      if (cv.max > 0 && lo > 0) barMark(s, Math.max(lo / cv.max, 0.004), 1, 10, "bar-fill");
      append(ul, h("li", { class: r.id === "aws" ? "k-aws" : "k-eu" }, h("div", { class: "bar-row" },
        h("span", { class: "bar-name" }, h("span", { class: "nm", text: r.label }), r.sub ? h("span", { class: "sub", text: r.sub }) : null),
        h("span", { class: "bar-track" }, s),
        h("span", { class: "bar-amt" }, h("span", { class: "num amt", text: rangeText(r.low, r.high, true) }), r.pct ? h("span", { class: "num more", text: r.pct }) : null))));
    });
    return ul;
  }

  // indexLine names the prices of the comparison: the index, its date, its licence.
  function indexLine(c) {
    var ix = (c && c.index) || {};
    return h("p", { class: "hint" }, "EU list prices of " + (ix.date || "") + ", excluding VAT, from the ",
      h("a", { href: ix.url || EU_PRICES_HREF, target: "_blank", rel: "noopener noreferrer", text: ix.name || "EU Cloud Price Index" }),
      " by MoveInfra (", h("a", { href: ix.license_url || null, target: "_blank", rel: "noopener noreferrer", text: ix.license || "CC BY 4.0" }),
      "), built into CostMap. An estimate, not a quote.");
  }

  // euCompareCard is the section "On EU clouds": the compared part of AWS against each EU provider, the coverage,
  // where the prices come from, and the call about the move. full is the head of its own page.
  function euCompareCard(c, full) {
    var cv = compareView(c);
    var card = h("section", { class: "card chart eu-card span-all", id: full ? "eu-summary" : "eu-compare" },
      h("div", { class: "card-head" }, h(full ? "h2" : "h2", { text: full ? "Per month" : "On EU clouds" }), full ? null : h("a", { href: "#/compare", text: "Per resource" })));
    if (cv.empty) {
      append(card, h("p", { class: "hint", text: c && c.eu_accounts && c.eu_accounts.length && !c.aws ? "No AWS resource with an estimate: nothing to compare." : "No AWS resource could be compared." }));
    } else {
      append(card, compareBars(cv), h("p", { class: "coverage", id: full ? "eu-coverage-page" : "eu-coverage" }, cv.coverage, " ",
        full ? null : h("a", { href: "#/compare", text: "What is not compared" })));
    }
    (c && c.eu_accounts || []).forEach(function (e) { append(card, h("p", { class: "hint", text: e.name + " is already on an EU-owned cloud (" + e.provider + ")." })); });
    append(card, indexLine(c));
    if (!cv.empty) append(card, callToAction(c, full ? "call-btn-page" : "call-btn"));
    return card;
  }

  // euFrom is the green "from ≈ €X on EU clouds" next to the number of a header. It opens a small panel: the
  // cheapest option, the four providers, one line and the call about the move. Esc or a click elsewhere closes it.
  function euFrom(f, id) {
    if (!f) return null;
    var best = f.best;
    var list = h("ul", { class: "eu-mini" }, f.items.map(function (it) {
      return h("li", { class: it === best ? "best" : null }, h("span", { class: "nm", text: it.name + (it.plan ? " " + it.plan : "") }), h("span", { class: "num amt", text: rangeText(it.low, it.high) }));
    }));
    var call = f.call || {};
    var pop = h("div", { class: "about-pop eu-pop", role: "group", "aria-label": "On EU clouds" },
      h("p", null, h("strong", { text: "Cheapest: " + best.name + (best.plan ? " " + best.plan : "") })), list,
      f.coverage ? h("p", { class: "hint", text: "Compared " + f.coverage.replace(/^for /, "") + "; list prices, excluding VAT, " + EU_INDEX_DATE + "." }) : h("p", { class: "hint", text: "List prices, excluding VAT, " + EU_INDEX_DATE + "." }),
      h("p", { text: "Want the details and a fixed price for the move?" }),
      h("div", { class: "cta" }, h("a", { class: "btn cta-btn", id: id + "-call", href: call.url || CALL_URL, target: "_blank", rel: "noopener noreferrer", text: call.text || CALL_TEXT }),
        h("span", { class: "hint", text: call.sub || CALL_SUB }), callOffer(call)));
    var box = h("details", { class: "about eu-from", id: id },
      h("summary", null, h("span", { class: "nb", text: "from " + fmtWhole(f.from) }), " on EU clouds", f.coverage ? h("small", { text: " " + f.coverage }) : null), pop);
    box.addEventListener("toggle", function () {
      if (!box.open) return;
      box.classList.remove("right");
      var r = pop.getBoundingClientRect(), w = document.documentElement.clientWidth;
      if (r.right > w - 8) box.classList.add("right");
    });
    return box;
  }

  // rangeParts is an estimate of a table cell: one amount, or a range as two pieces that may stand on two lines
  // (never broken inside an amount).
  function rangeParts(cell) {
    if (!cell || !cell.low) return h("span", { class: "num amt", text: "—" });
    if (!cell.high || cell.high.micro === cell.low.micro) return h("span", { class: "num amt", text: fmtMoney(cell.low) });
    var t = rangeText(cell.low, cell.high);
    var i = t.indexOf("–");
    return h("span", { class: "range" }, h("span", { class: "num amt", text: t.slice(0, i + 1) }), h("wbr"), h("span", { class: "num amt", text: t.slice(i + 1) }));
  }

  // euCompareSection is the section of the overview of all accounts, or nothing while the comparison loads, when
  // it failed, and when there is no AWS resource at all.
  function euCompareSection() {
    var c = S.compare.data;
    if (!c || !c.aws) return null;
    return euCompareCard(c, false);
  }

  PAGES.compare = function () {
    var screen = h("div", { class: "page" }, pageHead("On EU clouds", "The AWS resources of the latest scans at the list prices of UpCloud, Hetzner, Scaleway, OVHcloud and Exoscale"));
    var cs = S.compare;
    if (cs.err) {
      append(screen, h("p", { class: "notice err", role: "alert", text: "Could not load the comparison: " + cs.err.message }), h("p", null, h("button", { type: "button", class: "btn", text: "Try again", on: { click: loadCompare } })));
      replace($("main"), screen);
      return;
    }
    var c = cs.data;
    if (!c) {
      append(screen, h("p", { class: "muted", role: "status", text: "Loading…" }));
      replace($("main"), screen);
      return;
    }
    append(screen, euCompareCard(c, true));
    var rows = c.rows || [];
    var compared = rows.filter(function (r) { return r.compared; });
    var not = rows.filter(function (r) { return !r.compared; });
    var provs = c.providers || [];
    if (compared.length) {
      // Each row has a button that opens the equivalents under it, in a row of their own (also on a phone).
      var body = [];
      compared.forEach(function (r, n) {
        var cc = compareCells(c, r);
        var eqId = "eq-" + n;
        var eqRow = h("tr", { class: "eq-row", id: eqId, hidden: true }, h("td", { colspan: String(2 + provs.length), class: "eq" },
          h("ul", null, cc.cells.map(function (x) { return h("li", null, h("strong", { text: x.provider.name + ": " }), x.cell ? x.cell.match : "—"); }))));
        var btn = h("button", { type: "button", class: "eq-btn", "aria-expanded": "false", "aria-controls": eqId, text: (r.what || "Equivalents") + " ▸" });
        btn.addEventListener("click", function () { var open = eqRow.hidden; eqRow.hidden = !open; btn.setAttribute("aria-expanded", String(open)); btn.textContent = (r.what || "Equivalents") + (open ? " ▾" : " ▸"); });
        body.push(h("tr", null,
          h("td", { class: "col-name", "data-label": "Resource" }, h("a", { class: "nm", href: href("resource", r.resource), text: r.label }),
            h("span", { class: "sub", text: [r.kind_label, r.region, r.account].filter(Boolean).join(" · ") }), btn,
            r.rest ? h("span", { class: "sub", text: r.rest + "." }) : null, r.rough ? h("span", { class: "sub", text: "Rough: a managed database price scaled to the size." }) : null),
          h("td", { class: "r amount", "data-label": "AWS" }, h("span", { class: "num amt", text: fmtMoney(r.compared) }),
            r.aws && r.compared && r.aws.micro !== r.compared.micro ? h("span", { class: "num more", text: "of " + fmtMoney(r.aws) }) : null,
            r.up_to ? h("span", { class: "num more", text: "+ up to " + fmtMoney(r.up_to) }) : null),
          cc.cells.map(function (x, i) {
            return h("td", { class: "r amount" + (i === cc.best ? " best" : ""), "data-label": x.provider.name, title: x.cell ? x.provider.name + ": " + x.cell.match : null },
              rangeParts(x.cell), i === cc.best ? h("span", { class: "sr-only", text: " (lowest)" }) : null);
          })), eqRow);
      });
      var perResource = simpleTable("Per resource", [["Resource"], ["AWS", "r"]].concat(provs.map(function (p) { return [p.name, "r"]; })), body);
      perResource.querySelector("table").classList.add("compare-table");
      append(screen, h("h2", { class: "sec-title", text: "Per resource" }), perResource);
      if (c.up_to_note !== false) append(screen, h("p", { class: "hint", text: "Upper bounds (data transfer) are shown with the resource and are in no total. The lowest price of a row is marked." }));
    }
    if (not.length) {
      append(screen, h("h2", { class: "sec-title", id: "not-compared", text: "Not compared (" + not.length + ")" }),
        simpleTable("Not compared", [["Resource"], ["AWS per month", "r"], ["Why"]], not.map(function (r) {
          return h("tr", null,
            h("td", { class: "col-name", "data-label": "Resource" }, h("a", { class: "nm", href: href("resource", r.resource), text: r.label }), h("span", { class: "sub", text: [r.kind_label, r.region, r.account].filter(Boolean).join(" · ") })),
            h("td", { class: "r", "data-label": "AWS per month" }, h("span", { class: "num amt", text: r.aws ? fmtMoney(r.aws) : r.up_to ? "up to " + fmtMoney(r.up_to) : "—" })),
            h("td", { "data-label": "Why", text: r.reason || "" }));
        })));
    }
    if ((c.free || 0) > 0) append(screen, h("p", { class: "hint", text: plural(c.free, "AWS resource costs", "AWS resources cost") + " nothing (stopped, free or included) and " + (c.free === 1 ? "is" : "are") + " left out." }));
    var how = h("details", { class: "card notes", id: "how-compared" }, h("summary", null, h("h2", { text: "How it is compared" })));
    var ul = h("ul", { class: "stack" });
    (c.notes || []).forEach(function (n) { ul.appendChild(h("li", { text: n })); });
    append(how, ul, h("p", { class: "hint", text: "List prices per month, before discounts and taxes. The rules are those of MoveInfra's cloud bill analyzer, so both tools pick the same equivalents." }));
    var ix = c.index || {};
    append(how, h("p", { class: "hint", text: "Prices: " + (ix.credit || "") + ", prices of " + (ix.date || "") + ", " + (ix.license || "") + " (" + (ix.license_url || "") + "). " + (ix.changes || "") }));
    if (c.fx_rate) append(how, h("p", { class: "hint", text: "≈ marks amounts converted at 1 EUR = " + c.fx_rate.toFixed(4) + " USD, ECB reference rate" + (c.fx_date ? " of " + c.fx_date : "") + "." }));
    append(screen, how);
    replace($("main"), screen);
  };

  // billedCard is "Billed vs estimate" of one account (CostMap Pro): one line, and the services behind "Details".
  // The billed amounts are the provider's; the page only shows what GET /api/billed computed. The open edition shows
  // where to get it; the static demo and the made-up accounts show nothing.
  function billedCard(a) {
    if (STATIC || a.provider === "demo") return null;
    var card = h("section", { class: "card billed-card", id: "billed-card", "aria-labelledby": "billed-title" },
      h("div", { class: "card-head" }, h("h2", { id: "billed-title", text: "Billed vs estimate" }), h("span", { class: "pro-tag", text: "Pro" })));
    if (isOpen()) {
      append(card, h("p", { class: "hint", text: "What the provider billed this month and last month, next to CostMap's estimate, by service." }),
        h("p", { id: "billed-pro" }, proLink("billed-pro-link")));
      return card;
    }
    loadBilled(a.id);
    var e = S.billed[a.id] || {};
    if (e.err) { append(card, h("p", { class: "notice err", role: "alert", text: "Could not load the billed amounts: " + e.err.message })); return card; }
    var c = e.data;
    if (!c) { append(card, h("p", { class: "muted", role: "status", text: "Loading…" })); return card; }
    if (c.state === "none") return null;
    append(card, h("p", { class: "billed-headline", id: "billed-headline", text: c.headline || "" }));
    if (c.state !== "ok") {
      append(card, h("p", { class: "hint", id: "billed-msg", text: c.message || "" }));
      if (c.link === "#/settings") append(card, h("p", null, h("a", { class: "btn small", href: "#/settings", id: "billed-settings", text: "Open Settings" })));
      else if (c.link) append(card, h("p", null, h("a", { class: "btn small", id: "billed-link", href: c.link, target: "_blank", rel: "noopener noreferrer", text: "Open the console page" })));
      return card;
    }
    var sub = [c.source, c.credits].filter(Boolean).join(", ");
    if (c.this_month) sub += " · this month so far " + fmtMoney(c.this_month.billed);
    append(card, h("p", { class: "hint", text: sub }));
    var rows = (c.rows || []).map(function (r) {
      var cell = function (m, label) { return h("td", { class: "r", "data-label": label }, h("span", { class: "num amt", text: m ? fmtMoney(m) : "—" })); };
      return h("tr", null,
        h("td", { class: "col-name", "data-label": "Service" }, h("span", { class: "nm", text: r.service }), r.note ? h("span", { class: "sub", text: r.note }) : null),
        cell(r.last_month, "Last month"), cell(r.this_month, "This month so far"),
        r.not_read ? h("td", { class: "r notread", "data-label": "Estimate", text: "not read by CostMap" }) : cell(r.estimate, "Estimate"));
    });
    var details = h("details", { class: "billed-details", id: "billed-details" }, h("summary", { text: "Details" }),
      simpleTable("Billed vs estimate by service", [["Service"], ["Last month", "r"], ["This month so far", "r"], ["Estimate per month", "r"]], rows));
    var notes = h("ul", { class: "stack hint" });
    if (c.last_month && c.last_month.credits) notes.appendChild(h("li", { text: "Credits and refunds of " + c.last_month.period + ": " + fmtMoney(c.last_month.credits) + "." }));
    if (c.last_month && c.last_month.native && c.last_month.billed && c.last_month.native.currency !== c.last_month.billed.currency) notes.appendChild(h("li", { text: "Billed " + c.last_month.period + " as the provider states it: " + fmtMoney(c.last_month.native) + "." }));
    (c.notes || []).forEach(function (n) { notes.appendChild(h("li", { text: n })); });
    if (c.read && fmtDateTime(c.read)) notes.appendChild(h("li", { text: "Read " + fmtDateTime(c.read) + "." }));
    append(details, notes);
    append(card, details);
    return card;
  }

  // reportAction is "Generate report" of the overview of all accounts (CostMap Pro): a download of one HTML file
  // through the export of the page. The open edition shows where to get it; the static demo has none.
  function reportAction() {
    if (STATIC || !hasScan()) return null;
    if (isOpen()) return h("p", { class: "hint report-pro", id: "report-pro" }, "Report for all accounts: ", proLink("report-pro-link"));
    return h("a", { class: "btn small", id: "report-all", href: "/api/report?currency=" + encodeURIComponent(currencyParam(S.currency)), download: "costmap-report.html",
      title: "One HTML file with every account, to print or save as PDF", text: "Generate report" });
  }

  PAGES.overview = function () {
    var scope = scopeAccount();
    var a = scope ? accountById(scope) : null;
    var screen = h("div", { class: "page" });
    timeCharts = [];
    laterCharts = [];
    if (!accountsOf().length) {
      append(screen, pageHead("All accounts", ""), emptyState("No account connected yet.", "Prices come from public price lists. Nothing leaves this computer unless you ask the Advisor.", h("a", { class: "btn primary", href: "#/add", text: "Add an account" })));
      replace($("main"), screen);
      return;
    }
    var title = a ? a.name || a.id : "All accounts";
    var sub = a ? [providerLabel(a.provider), a.cloud_id, a.aws_profile ? "profile " + a.aws_profile : "", a.aws_key ? "key " + a.aws_key : "", a.gcp_project && a.gcp_project !== a.cloud_id ? "project " + a.gcp_project : ""].filter(Boolean).join(" · ") : plural(accountsOf().length, "account", "accounts");
    append(screen, pageHead(title, sub, a ? null : reportAction()));
    if (a && a.locked) append(screen, h("p", { class: "notice warn", text: "Over the plan limit: not scanned. " + limitLine() }));
    if (a && a.last_error && accountHealth(a, null, S.lastStatus[a.id]) === "failed") append(screen, h("p", { class: "notice err", role: "alert", text: "The last scan of this account failed: " + a.last_error + (validTime(a.last_scan) !== null ? " Showing the scan before it." : "") }));
    var wait = loadingOrError();
    if (wait) { append(screen, wait); replace($("main"), screen); return; }
    var tree = S.tree;
    var node = a ? accountNode(tree, a.id) : null;
    var scanned = a ? validTime(a.last_scan) !== null && !!node : hasScan();
    if (!scanned) {
      append(screen, emptyState(a && a.scanning || anyScanning() ? "Scanning…" : "No scan yet.", "",
        h("button", { type: "button", class: "btn primary", text: "Scan now", disabled: anyScanning() || (a && a.locked), on: { click: function () { startScan(a ? [a.id] : null); } } })));
      replace($("main"), screen);
      return;
    }
    var t = tree.totals || {};
    var months, upTo, billed, atLeast, notPriced, billedNote = "";
    var counts = a ? navCounts(node) : null;
    if (a) {
      months = node.monthly ? [node.monthly] : []; upTo = node.up_to ? [node.up_to] : []; billed = node.billed ? [node.billed] : [];
      atLeast = !!node.at_least; notPriced = node.not_priced || 0;
    } else {
      months = totalParts(t, "monthly"); upTo = totalParts(t, "up_to"); billed = totalParts(t, "billed"); atLeast = !!t.at_least; notPriced = t.not_priced || 0;
      if (billed.length) { var scopeB = billedScope(tree); if (scopeB.only) billedNote = scopeB.only + " only"; }
    }
    // One number, and at most one more: the possible saving, else the billed amount. The rest is folded.
    var eur = !a && S.eurTotals ? S.eurTotals : null;
    var unknown = costUnknown(summaryTotal(months, eur && eur.monthly), notPriced);
    var tiles = h("div", { class: "tiles summary", role: "group", "aria-label": "Summary" },
      headline(months, upTo, atLeast, eur && eur.monthly, notPriced, a ? "#/a/" + encodeURIComponent(a.id) + "/notpriced" : "#/notpriced"));
    // The lowest total on EU clouds for what was compared, with its coverage: of all accounts, or of this account.
    var cmpData = null;
    if (!a) cmpData = S.compare.data;
    else if (a.provider !== "upcloud") { loadCompareAccount(a.id); cmpData = (S.compareAcct[a.id] || {}).data || null; }
    var fromEl = unknown ? null : euFrom(euFromOf(cmpData), a ? "eu-from-acct" : "eu-from-all");
    if (fromEl) append(tiles.firstChild, fromEl);
    var saving = a ? [] : totalParts(t, "saving");
    var billedText = billed.length ? fmtMoneyList(billed) + " (" + [t.billed_period ? periodName(t.billed_period, now()) : "", billedNote, "from the provider"].filter(Boolean).join(", ") + ")" : "";
    var savingOne = summaryTotal(saving, eur && eur.saving);
    var billedOne = summaryTotal(billed, eur && eur.billed);
    if (a) { /* the page of one account: one number */ }
    else if (savingOne) append(tiles, tile("Possible saving", "up to " + fmtWhole(savingOne), "per month, at list price", "tile-saving"));
    else if (billedOne) append(tiles, tile("Billed so far", fmtWhole(billedOne), t.billed_period ? periodName(t.billed_period, now()) : "from the provider", "tile-billed"));
    var how = howCalculated([
      ["Estimate", summaryDetail(months, [], atLeast) + (atLeast ? ": a lower bound, some of the account could not be read" : "")],
      ["Upper bounds", upTo.length ? "+ up to " + fmtMoneyList(upTo) + ", not in the total" : ""],
      ["Converted", months.length > 1 && eur && eur.monthly ? "The one number is the total in EUR at the ECB reference rate; amounts in different currencies are never added up otherwise." : ""],
      ["Possible saving", saving.length ? "up to " + fmtMoneyList(saving) + " per month (" + SAVING_TOTAL_NOTE + ")" : ""],
      ["Billed so far", billedText],
      ["Resources", fmtNumber(a ? node.count || 0 : t.resources || 0, 0) + (a && node.note ? " · " + node.note : "")],
      ["Not priced", notPriced > 0 ? plural(notPriced, "resource", "resources") + ", not in the total" : ""]]);
    var chips = h("div", { class: "chips" });
    var nf = a ? counts.findings : t.findings || 0, ng = a ? counts.notScanned : t.gaps || 0;
    if (nf > 0) append(chips, chipLink(plural(nf, "finding", "findings"), href("findings", scope)));
    if (notPriced > 0) append(chips, chipLink(notPriced + " not priced", href("notpriced", scope)));
    if (ng > 0) append(chips, chipLink(ng + " not scanned" + (atLeast ? ": the total is a lower bound" : ""), href("notscanned", scope)));

    // The charts: by category, the largest resources, by zone, by kind. Each row opens the matching list.
    var mixed = !a && mixedCurrencies(tree);
    var cats = a ? categoriesOf(node) : tree.groups || [];
    var grid = h("div", { class: "charts" });
    if (mixed) {
      append(grid, h("p", { class: "notice", text: "Each account is shown in its own currency, and amounts in different currencies are never added up, so there are no charts of all accounts together. Open an account for its charts, or choose EUR or USD." }));
      if (!a) append(grid, euCompareSection());
    } else {
      var catCard = chartCard("Cost by category", "", categoryDonut(cats, months[0] || null, atLeast, upTo, notPriced, scope));
      catCard.classList.add("span-all");
      append(grid, catCard);
      if (!a) append(grid, euCompareSection());
      var res = topBy(resourceRows(a ? cats : ((tree.accounts || []).reduce(function (all, an) { return all.concat(categoriesOf(an)); }, []))), 8, a ? "" : tree.currency);
      var accountOf = {};
      if (!a) (tree.accounts || []).forEach(function (an) { resourceRows(categoriesOf(an)).forEach(function (rn) { accountOf[rn.id] = an.label; }); });
      append(grid, chartCard("Largest resources", "", barList(res.map(function (rn) {
        return { label: rn.label, sub: [rn.type, a ? rn.zone : accountOf[rn.id]].filter(Boolean).join(" · "), money: rn.monthly, upTo: rn.up_to, href: href("resource", rn.resource) };
      }), { label: "Largest resources" })));
      var zones = (a ? node.zones : tree.zones) || [];
      var zItems = zones.filter(function (z) { return z.monthly && z.monthly.micro > 0; }).slice(0, 8);
      append(grid, chartCard("Cost by zone or region", zones.length > zItems.length ? "Top " + zItems.length + " of " + zones.length : "",
        barList(zItems.map(function (z) { return { label: z.label, sub: plural(z.count || 0, "resource", "resources"), money: z.monthly, upTo: z.up_to, href: z.label === "No zone" ? null : href("list", scope, { zone: z.label }) }; }), { label: "Cost by zone or region" })));
      var kinds = [];
      cats.forEach(function (c) { (c.children || []).forEach(function (k) { kinds.push(k); }); });
      var kTop = kinds.filter(function (k) { return k.monthly && k.monthly.micro > 0; }).sort(function (x, y) { return y.monthly.micro - x.monthly.micro; }).slice(0, 10);
      append(grid, chartCard("Cost by kind", kinds.length > kTop.length ? "Top " + kTop.length + " of " + kinds.length : "",
        barList(kTop.map(function (k) { return { label: k.label, sub: plural(k.count || 0, "resource", "resources"), money: k.monthly, upTo: k.up_to, href: href("list", scope, { kind: kindKey(k.id) }) }; }), { label: "Cost by kind" })));
    }
    var demo = a ? a.provider === "demo" : accountsOf().some(function (acc) { return acc.provider === "demo"; });
    var time = h("section", { class: "card chart wide" }, h("div", { class: "card-head" }, h("h2", { text: "Estimate over time" }), demo ? h("span", { class: "hint", text: "Earlier scans: made up" }) : null));
    if (a) {
      loadAccountHistory(a.id);
      append(time, overTimeBox("acct-" + a.id, "Estimate of " + (a.name || a.id) + " over time", function () { return S.hist[a.id]; }));
    } else {
      var multi = h("div", { class: "multiples" });
      accountsOf().forEach(function (acc) {
        if (validTime(acc.last_scan) === null) return;
        loadAccountHistory(acc.id);
        append(multi, h("div", null, h("h3", null, h("a", { href: href("overview", acc.id), text: acc.name || acc.id })),
          overTimeBox("acct-" + acc.id, "Estimate of " + (acc.name || acc.id) + " over time", function () { return S.hist[acc.id]; })));
      });
      append(time, multi);
    }
    var facts = [];
    var hours = hoursFor(tree.hours, a ? a.name : "");
    if (hours) facts.push(h("p", { text: "Hours per month: " + hours + "." }));
    var fx = fxLine(t);
    if (fx) facts.push(h("p", null, fx));
    if (!mixed) facts.push(h("p", { text: "Charts show the estimate; upper bounds are given in words, never drawn into a total or a slice." }));
    if (saving.length) facts.push(h("p", { text: "Possible saving: " + SAVING_TOTAL_NOTE + "." }));
    if (demo) facts.push(h("p", { text: DEMO_HISTORY }));
    append(screen, tiles, how, chips.firstChild ? chips : null, a ? billedCard(a) : null, grid, time, overviewNotes(tree.notes, a ? a.name : "", facts));
    replace($("main"), screen);
    requestAnimationFrame(drawOverTime);
  };
  /* ------------------------------------------------------------------ resource lists */

  // listInfo says what a list page shows: the kind rows its resources come from, the names for its title and
  // breadcrumb, and the row of the tree whose sums are the totals of the list (the page adds nothing up).
  function listInfo(scope, p) {
    var tree = S.tree;
    var out = { sources: [], category: "", catKey: "", kind: "", total: null, multiKind: false, multiAccount: !scope, zoneScope: false };
    if (!tree) return out;
    var accounts = scope ? [accountNode(tree, scope)].filter(Boolean) : (tree.accounts || []);
    var label = function (an) { return an.label || an.id.slice(2); };
    accounts.forEach(function (an) {
      categoriesOf(an).forEach(function (c) {
        if (p.cat && categoryKey(c.id) !== p.cat) return;
        (c.children || []).forEach(function (k) {
          if (p.kind && kindKey(k.id) !== p.kind) return;
          out.sources.push({ node: k, account: an.id.slice(2), accountLabel: label(an), category: c });
          if (p.kind || p.cat) { out.category = c.label; out.catKey = categoryKey(c.id); }
          if (p.kind) out.kind = k.label;
        });
      });
    });
    var kinds = {};
    out.sources.forEach(function (s) { kinds[kindKey(s.node.id)] = true; });
    out.multiKind = Object.keys(kinds).length > 1;
    out.multiAccount = !scope && accounts.length > 1;
    // The totals: the server's sum of exactly what the list holds before its filters.
    if (scope) {
      var an = accounts[0];
      if (!an) return out;
      if (p.kind) out.total = out.sources[0] ? out.sources[0].node : null;
      else if (p.cat) out.total = categoriesOf(an).filter(function (c) { return categoryKey(c.id) === p.cat; })[0] || null;
      else if (p.zone) { out.total = (an.zones || []).filter(function (z) { return z.label === p.zone; })[0] || null; out.zoneScope = true; }
      else out.total = an;
    } else {
      var groups = tree.groups || [];
      if (p.kind) groups.forEach(function (g) { (g.children || []).forEach(function (k) { if (kindKey(k.id) === p.kind) { out.total = k; out.kind = k.label; out.category = g.label; out.catKey = categoryKey(g.id); } }); });
      else if (p.cat) out.total = groups.filter(function (g) { return categoryKey(g.id) === p.cat; })[0] || null;
      else if (p.zone) { out.total = (tree.zones || []).filter(function (z) { return z.label === p.zone; })[0] || null; out.zoneScope = true; }
      else { var t = tree.totals || {}; out.total = { monthly: t.by_currency && t.by_currency.length ? null : t.monthly, up_to: t.up_to, not_priced: t.not_priced, count: t.resources, parts: totalParts(t, "monthly") }; }
    }
    return out;
  }

  // stateClass gives the colour of the state pill: running things green, stopped ones amber, failures red. The
  // word itself is always shown; the colour only repeats it.
  function stateClass(state) {
    var s = String(state || "").toLowerCase();
    if (/^(running|started|available|active|in[- ]use|attached|associated|ok|ready|healthy)$/.test(s)) return "good";
    if (/^(stopped|stopping|maintenance|pending|starting|modifying|backing-up|suspended|inactive|unattached|available-unattached)$/.test(s)) return "warn";
    if (/(error|fail|deleting|deleted|incompatible)/.test(s)) return "bad";
    return "plain";
  }

  function statePill(state) {
    return state ? h("span", { class: "pill state " + stateClass(state), text: state }) : h("span", { class: "muted", text: "—" });
  }

  function badgeList(badges) {
    return (badges || []).map(function (b) { return h("span", { class: "badge", text: b }); });
  }

  // amountCell shows an amount with what is added to it, each piece whole on its own line, nothing cut.
  function amountCell(n, cls) {
    var parts = amountParts(n, { monthly: n.monthly || null, upTo: n.up_to || null, notPriced: n.not_priced || 0 });
    var cell = h("td", { class: "r amount" + (cls ? " " + cls : ""), "data-label": "Per month" });
    if (parts.pre) append(cell, h("span", { class: "num more", text: parts.pre }));
    append(cell, h("span", { class: "num amt", text: parts.main || "—" }));
    parts.extras.forEach(function (x) { append(cell, h("span", { class: "num more", text: x })); });
    return cell;
  }

  function totalText(total) {
    if (!total) return [];
    var out = [];
    if (total.parts && total.parts.length > 1) out.push(fmtMoneyList(total.parts));
    else if (total.monthly) out.push((total.at_least ? "at least " : "") + fmtMoney(total.monthly));
    else if (total.up_to) return ["up to " + fmtMoney(total.up_to)];
    else out.push("—");
    if (total.not_priced > 0) out.push("+ " + fmtNumber(total.not_priced, 0) + " not priced");
    if (total.up_to) out.push("+ up to " + fmtMoney(total.up_to));
    return out;
  }

  PAGES.list = function () {
    var scope = scopeAccount();
    var p = Object.assign({}, S.route.params || {});
    var screen = h("div", { class: "page" });
    var wait = loadingOrError();
    if (wait) { append(screen, pageHead("Resources", ""), wait); replace($("main"), screen); return; }
    var info = listInfo(scope, p);
    var a = scope ? accountById(scope) : null;
    var title = info.kind || info.category || (p.zone ? "Resources in " + p.zone : "All resources");
    var where = a ? a.name || a.id : "all accounts";
    var f = { q: p.q || "", zone: info.zoneScope ? "" : p.zone || "", state: p.state || "", finding: p.finding || "", showFree: p.free === "1", sort: p.sort || "cost", dir: p.dir || "" };
    var res = listRows(info.sources, f);
    if (info.zoneScope) {
      // A zone of the overview: the resources of that zone in every kind.
      res = listRows(info.sources, Object.assign({}, f, { zone: p.zone }));
    }
    append(screen, pageHead(title, (info.category && info.kind ? info.category + " · " : "") + where));
    if (!info.sources.length) {
      append(screen, emptyState("Nothing here.", "The latest scans hold no resource of this kind" + (a ? " in this account." : ".")));
      replace($("main"), screen);
      return;
    }
    var keep = document.activeElement && document.activeElement.id;
    var caret = keep === "list-search" ? document.activeElement.selectionStart : null;
    var update = function (patch) {
      var next = Object.assign({}, p, patch);
      Object.keys(next).forEach(function (k) { if (next[k] === "" || next[k] == null) delete next[k]; });
      setParams(next);
      PAGES.list();
    };
    var debounce = 0;
    var search = h("input", { class: "input search", type: "search", id: "list-search", name: "search", value: f.q, placeholder: "Search name, id, address, type, zone", "aria-label": "Search " + title, autocomplete: "off", spellcheck: "false",
      on: { input: function () { clearTimeout(debounce); var v = search.value; debounce = setTimeout(function () { update({ q: v }); }, 150); } } });
    var pick = function (key, label, all, list, names) {
      var options = [["", all]].concat(list.map(function (x) { return [x, names ? names(x) : x]; }));
      if (f[key] && !options.some(function (o) { return o[0] === f[key]; })) options.push([f[key], f[key]]);
      return h("label", { class: "filter" }, h("span", { text: label }), select(label, options, f[key], function (v) { var o = {}; o[key] = v; update(o); }, { id: "list-" + key, name: key }));
    };
    var toolbar = h("div", { class: "toolbar" }, search,
      info.zoneScope ? null : pick("zone", "Zone", "All zones", res.options.zones),
      pick("state", "State", "Any state", res.options.states),
      res.options.badges.length ? pick("finding", "Finding", "With or without", ["*"].concat(res.options.badges), function (x) { return x === "*" ? "Any finding" : x; }) : null,
      h("label", { class: "check filter" }, h("input", { type: "checkbox", id: "list-free", name: "show-free", checked: f.showFree, on: { change: function (e) { update({ free: e.target.checked ? "1" : "" }); } } }), "Show free"),
      h("span", { class: "showing", role: "status", text: "Showing " + plural(res.rows.length, "resource", "resources") + " of " + fmtNumber(res.all, 0) + (res.hiddenFree ? " (" + res.hiddenFree + " free hidden)" : "") }),
      about("About the total", ["The total is computed by CostMap for all " + (info.kind || "resources") + " here, whatever the filters show.", "Upper bounds and resources without a price are not in it.", SCOPE_NOTE], true));
    append(screen, toolbar);

    var hasBilled = res.rows.some(function (r) { return r.n.billed; });
    var cols = [["state", "State"], ["name", "Name"], ["id", "Id"], ["type", "Type or plan"], ["zone", "Zone"], ["addr", "Address"]];
    if (info.multiKind) cols.push(["kind", "Kind"]);
    if (info.multiAccount) cols.push(["account", "Account"]);
    cols.push(["cost", "Per month"], ["basis", "Basis"]);
    if (hasBilled) cols.push(["billed", "Billed so far"]);
    var right = { cost: 1, billed: 1 };
    var head = h("tr", null, cols.map(function (c) {
      var th = h("th", { scope: "col", class: "col-" + c[0] + (right[c[0]] ? " r" : "") });
      if (c[0] === "basis") { th.textContent = c[1]; return th; }
      var active = f.sort === c[0];
      var dir = active ? (f.dir || SORT_DEFAULT[c[0]]) : "";
      th.setAttribute("aria-sort", active ? (dir === "desc" ? "descending" : "ascending") : "none");
      append(th, h("button", { type: "button", class: "sort", on: { click: function () {
        var next = active ? (dir === "desc" ? "asc" : "desc") : SORT_DEFAULT[c[0]];
        update({ sort: c[0] === "cost" && next === "desc" ? "" : c[0], dir: next === SORT_DEFAULT[c[0]] ? "" : next });
        var b = document.querySelector("th.col-" + c[0] + " button"); if (b) b.focus();
      } } }, c[1], h("span", { class: "sort-mark", "aria-hidden": "true", text: active ? (dir === "desc" ? "↓" : "↑") : "" })));
      return th;
    }));
    var body = h("tbody");
    res.rows.forEach(function (row) {
      var n = row.n;
      var link = h("a", { href: href("resource", n.resource), class: "nm", text: n.label || n.sub || n.resource });
      var cells = {
        state: h("td", { class: "col-state", "data-label": "State" }, statePill(n.state)),
        name: h("td", { class: "col-name", "data-label": "Name" }, link, n.badges && n.badges.length ? h("span", { class: "badges" }, badgeList(n.badges)) : null, n.note ? h("span", { class: "sub", text: n.note }) : null),
        id: h("td", { class: "col-id mono", "data-label": "Id", text: n.sub || "" }),
        type: h("td", { class: "col-type", "data-label": "Type or plan", text: n.type || "" }),
        zone: h("td", { class: "col-zone", "data-label": "Zone", text: n.zone || "" }),
        addr: h("td", { class: "col-addr mono", "data-label": "Address", text: n.addr || "" }),
        kind: h("td", { class: "col-kind", "data-label": "Kind", text: row.kindLabel }),
        account: h("td", { class: "col-account", "data-label": "Account", text: row.accountLabel }),
        cost: amountCell(n, "col-cost"),
        basis: h("td", { class: "col-basis", "data-label": "Basis", text: basisWord(n.basis) }),
        billed: h("td", { class: "r col-billed", "data-label": "Billed so far" }, n.billed ? h("span", { class: "num amt", text: fmtMoney(n.billed) }) : null)
      };
      var tr = h("tr", { class: "row-link" }, cols.map(function (c) { return cells[c[0]]; }));
      tr.addEventListener("click", function (e) { if (!e.target.closest("a, button") && !String(window.getSelection && window.getSelection()).length) go(href("resource", n.resource)); });
      append(body, tr);
    });
    if (!res.rows.length) append(body, h("tr", null, h("td", { colspan: String(cols.length), class: "muted none", text: res.hiddenFree && !f.q ? "Every resource here costs nothing by design. Tick “Show free” to list them." : "No resource matches the search and the filters." })));
    var filtered = res.rows.length !== res.all;
    var total = totalText(info.total);
    // The totals row has a cell under every column, so that it lines up whatever columns a narrow screen hides.
    var footCells = cols.map(function (c) {
      switch (c[0]) {
        case "name": return h("th", { scope: "row", class: "col-name total-label" }, "Total of all " + fmtNumber(info.total && info.total.count != null ? info.total.count : res.all, 0) + (filtered ? ", not only the rows shown" : ""));
        case "cost": return h("td", { class: "r amount col-cost", "data-label": "Total" }, total.map(function (x, i) { return h("span", { class: "num " + (i ? "more" : "amt"), text: x }); }));
        case "basis": return h("td", { class: "col-basis", "data-label": "Basis", text: info.total ? basisWord(info.total.basis) : "" });
        case "billed": return h("td", { class: "r col-billed", "data-label": "Billed so far" }, info.total && info.total.billed ? h("span", { class: "num amt", text: fmtMoney(info.total.billed) }) : null);
      }
      return h("td", { class: "col-" + c[0] + " blank" });
    });
    var foot = h("tfoot", null, h("tr", null, footCells));
    append(screen, h("div", { class: "card tablecard" }, h("table", { class: "table list", "aria-label": title + " in " + where }, h("thead", null, head), body, foot)));
    replace($("main"), screen);
    if (keep && $(keep)) { $(keep).focus(); if (caret != null && $(keep).setSelectionRange) { try { $(keep).setSelectionRange(caret, caret); } catch (e) { /* not a text field */ } } }
  };
  /* ------------------------------------------------------------------ resource detail */

  // openDetail reads GET /api/resource and GET /api/history of one resource. The page shows the detail from these
  // two answers alone; the tree is used only for the breadcrumb and the navigation.
  function openDetail(id, force) {
    var d = S.detail;
    if (d.id === id && (d.data || d.loading) && !force) return;
    var seq = ++d.seq;
    if (S.ai.id !== id) S.ai = { id: id };
    S.detail = d = { id: id, data: force && d.id === id ? d.data : null, err: null, hist: null, histErr: null, seq: seq, loading: true };
    var cur = encodeURIComponent(currencyParam(S.currency));
    api("GET", "/api/resource?id=" + encodeURIComponent(id) + "&currency=" + cur).then(function (data) {
      if (S.detail.seq !== seq) return;
      d.data = data || {};
    }, function (err) { if (S.detail.seq === seq) d.err = err; }).then(function () {
      if (S.detail.seq !== seq) return;
      d.loading = false;
      if (S.route.page === "resource") { renderChrome(); renderPage(); }
    });
    api("GET", "/api/history?id=" + encodeURIComponent(id) + "&currency=" + cur).then(function (hist) {
      if (S.detail.seq !== seq) return;
      d.hist = hist || { points: [] };
    }, function (err) { if (S.detail.seq === seq) d.histErr = err; }).then(function () {
      if (S.detail.seq !== seq || S.route.page !== "resource") return;
      renderChrome();
      if (d.data) { renderReport(); drawOverTime(); }
    });
  }

  function kv(pairs) {
    var dl = h("dl", { class: "kv" });
    pairs.forEach(function (p) { if (p[1] != null && p[1] !== "" && !(Array.isArray(p[1]) && !p[1].length)) append(dl, [h("dt", { text: p[0] }), h("dd", { class: p[2] ? "mono" : null }, p[1])]); });
    return dl.firstChild ? dl : null;
  }

  // about is a small "i" that opens a few lines about the numbers next to it: the caveats live here, said once,
  // not under every chart.
  function about(label, lines, right) {
    var items = (lines || []).filter(Boolean);
    if (!items.length) return null;
    var pop = h("div", { class: "about-pop" }, items.map(function (t) { return typeof t === "string" ? h("p", { text: t }) : t; }));
    var box = h("details", { class: "about" + (right ? " right" : "") }, h("summary", { "aria-label": label, title: label }, h("span", { class: "i", "aria-hidden": "true", text: "i" })), pop);
    // The few lines open beside the "i"; where they would leave the screen on one side, they open to the other.
    box.addEventListener("toggle", function () {
      if (!box.open) return;
      box.classList.toggle("right", !!right);
      var r = pop.getBoundingClientRect(), w = document.documentElement.clientWidth;
      if (r.right > w - 8) box.classList.add("right");
      else if (r.left < 8) box.classList.remove("right");
    });
    return box;
  }

  // tile is one of the big numbers at the top of a page: a label, the value, and a small line under it.
  function tile(label, value, sub, id, cls) {
    return h("div", { class: "tile" + (cls ? " " + cls : ""), id: id || null }, h("span", { class: "tile-label", text: label }),
      h("span", { class: "tile-value nb", text: value }), sub ? h("span", { class: "tile-sub", text: sub }) : null);
  }

  // basisLine says what the estimate of a resource is made of, in two words.
  function basisLine(lines) {
    var b = basisSummary(lines || []);
    return b === "list price and measured usage" ? "list price + measured" : b === "measured usage at list price" ? "measured usage" : b === "at list price" ? "list price" : "";
  }

  // resourceTiles is the one number of a resource page: its estimate per month (or "up to" for nothing but an
  // upper bound), a small word for its basis, and, for a compared AWS resource, the lowest price on EU clouds. The amount with attached items and the billed amount are rows at
  // the bottom of the Cost tab.
  function resourceTiles(d) {
    var r = d.resource || {};
    var box = h("div", { class: "tiles res-tiles", role: "group", "aria-label": "Amount" });
    var value, sub;
    if (d.monthly) { value = fmtMoney(d.monthly); sub = basisLine(r.lines) || "list price"; }
    else if (d.up_to) { value = "up to " + fmtMoney(d.up_to); sub = UPPER_NOTE; }
    else { value = "—"; sub = "not priced"; }
    var t = h("div", { class: "tile hero", id: "tile-month" },
      h("span", { class: "tile-value nb" }, h("span", { text: value }), h("small", { class: "per", text: " / month" })), h("span", { class: "tile-sub", text: sub }));
    append(box, t);
    if (EU_COMPARED[r.provider]) append(t, euFrom(euFromOf(euRowOf(d)), "eu-from"));
    return box;
  }

  // factsPanel holds what the resource is: type, zone, addresses, ids, tags, what it is attached to. Open beside
  // the tabs on a wide screen, folded on a narrow one.
  function factsPanel(d) {
    var r = d.resource || {};
    var wide = !!(window.matchMedia && window.matchMedia("(min-width: 1100px)").matches);
    var box = h("details", { class: "card facts", id: "facts", open: wide }, h("summary", null, h("h2", { text: "Facts" })));
    append(box, kv([["Type", r.type], [r.zone ? "Zone" : "Region", r.zone || r.region], ["Addresses", (r.addresses || []).join(", "), true],
      ["Created", fmtDate(r.created)], ["Account", d.account_name], ["Kind", r.kind_label], ["Id", r.id, true]]));
    var parents = attachedToList(d);
    if (parents.length) append(box, h("h3", { text: "Attached to" }), refList(parents, "attached-to"));
    var tags = Object.keys(r.tags || {}).sort().map(function (k) { return [k, r.tags[k]]; });
    if (tags.length) append(box, h("h3", { text: "Tags" }), kv(tags));
    var attrs = Object.keys(r.attrs || {}).sort().map(function (k) { return [k.replace(/_/g, " "), r.attrs[k]]; });
    if (attrs.length) append(box, h("details", { class: "attrs" }, h("summary", { text: "More (" + attrs.length + ")" }), kv(attrs)));
    return box;
  }

  function refList(list, id) {
    var ul = h("ul", { class: "refs", id: id });
    list.forEach(function (a) {
      append(ul, h("li", null, a.resource ? h("a", { href: href("resource", a.resource), class: "nm", text: a.label }) : h("span", { class: "mono", text: a.label }),
        a.type ? h("span", { class: "hint", text: " " + a.type }) : null, a.amount ? h("span", { class: "num amt", text: a.amount }) : null));
    });
    return ul;
  }

  // ---- the Cost tab: a donut of what the estimate is made of, the upper bounds apart under it

  // partSub is the second line of a part of the Cost tab: how an own line is priced, or what an attached item is
  // and where it is counted.
  function partSub(p, bound) {
    if (bound) return (p.own ? "" : "attached · ") + (p.window || "");
    if (p.own) return [basisWord(p.basis), p.window].filter(Boolean).join(", ");
    return [p.sub, p.home ? "counted under " + p.home.replace(/^→\s*/, "") : ""].filter(Boolean).join(" · ");
  }

  // costDonut is the chart of the Cost tab: the cost lines of the resource and each attached item, in that order,
  // as the parts of the estimate with attached items (the centre). Five parts at most get their own colour; past
  // that the smallest are folded into one grey "Other" slice, and the legend still lists each of them. A part
  // without a price is listed without a slice.
  function costDonut(c, total) {
    var priced = c.counted.filter(function (p) { return p.money && p.money.micro > 0; });
    var fold = priced.length > DONUT_MAX - 1 ? foldParts(priced, DONUT_MAX, function (p) { return p.money.micro; }) : { kept: priced, rest: [] };
    var slices = fold.kept.map(function (p, i) { return { money: p.money, slot: i + 1, name: p.label, part: p }; });
    if (fold.rest.length) {
      var other = { micro: 0, currency: fold.rest[0].money.currency, converted: false };
      fold.rest.forEach(function (p) { other.micro += p.money.micro; other.converted = other.converted || !!p.money.converted; });
      slices.push({ money: other, slot: 0, name: "Other (" + fold.rest.length + ")" });
    }
    var ordered = fold.kept.concat(fold.rest);
    var shares = donutShares(ordered.map(function (p) { return p.money.micro; }));
    var rows = ordered.map(function (p, i) {
      var kept = i < fold.kept.length;
      return { slice: kept ? i : slices.length - 1, slot: kept ? i + 1 : 0, label: p.label, sub: partSub(p, false), nameHref: p.resource ? href("resource", p.resource) : null,
        amount: fmtMoney(p.money), share: shares[i] };
    });
    c.counted.filter(function (p) { return !(p.money && p.money.micro > 0); }).forEach(function (p) {
      rows.push({ slice: null, slot: null, label: p.label, sub: partSub(p, false), nameHref: p.resource ? href("resource", p.resource) : null, amount: p.money ? fmtMoney(p.money) : "—", share: "" });
    });
    return donutChart({ title: "What the estimate is made of", slices: slices, rows: rows,
      centre: { amount: total ? fmtMoney(total) : "", sub: c.attached ? "with attached items" : "per month" } });
  }

  // boundList shows the upper bounds of the Cost tab apart from the estimate: hatched bars on the scale of the
  // estimate, each "up to" its amount, in no total.
  function boundList(c, total) {
    var top = total && total.micro > 0 ? total : null;
    c.bounds.forEach(function (p) { if (p.money && p.money.micro > (top ? top.micro : 0)) top = p.money; });
    var max = top ? top.micro : 0;
    return h("div", { class: "bounds" }, h("h3", { class: "tab-title", text: "Not in the estimate" }),
      barList(c.bounds.map(function (p) { return { label: p.label, sub: partSub(p, true), money: p.money, kind: "bound" }; }), { max: max, track: true, cls: "bound-list", label: "Upper bounds, not in the estimate" }),
      h("p", { class: "hint", text: "What these lines can cost at most, hatched" + (top ? ", the full track is " + fmtMoney(top) + (top === total ? ", the estimate" : "") : "") + ". In no total." }));
  }

  // costTotals are the small total rows at the bottom of the Cost tab: the estimate with attached items and the
  // amount the provider billed so far, each as the server sent it.
  function costTotals(d) {
    var r = d.resource || {};
    var rows = [];
    if (d.attached && d.attached.length && d.with_attached) rows.push(["With attached items", plural(d.attached.length, "item", "items"), fmtMoney(d.with_attached), "tot-with"]);
    if (r.billed) {
      var billed = d.billed_shown || { micro: r.billed.amount_micro, currency: r.billed.currency };
      rows.push(["Billed so far", (r.billed.period ? periodName(r.billed.period, now()) + ", " : "") + "from the provider", fmtMoney(billed), "tot-billed"]);
    }
    if (!rows.length) return null;
    return h("ul", { class: "cost-totals", "aria-label": "Totals" }, rows.map(function (x) {
      return h("li", { id: x[3] }, h("span", { class: "dl-name" }, h("span", { class: "nm", text: x[0] }), h("span", { class: "sub", text: x[1] })), h("span", { class: "num amt", text: x[2] }));
    }));
  }

  function costTab(d) {
    var c = compositionOf(d);
    var box = h("div", { class: "tab-body" });
    var total = c.total;
    if (c.counted.length) append(box, costDonut(c, total));
    append(box, costTotals(d));
    if (c.bounds.length) append(box, boundList(c, total));
    var np = notPricedNotice(d);
    if (np) append(box, h("p", { class: "notice warn", text: np }));
    var r = d.resource || {};
    var hint = currencyHint(d);
    var dates = [];
    (r.lines || []).forEach(function (l) { if (l.price_date && dates.indexOf(l.price_date) < 0) dates.push(l.price_date); });
    append(box, h("div", { class: "tab-foot" }, h("span", { class: "hint", text: "Estimate per month at list price" + (dates.length ? ", prices of " + dates.join(", ") : "") + "." }),
      about("About these numbers", [SCOPE_NOTE, c.bounds.length ? "Upper bounds are drawn hatched under the estimate and are in no total." : "",
        c.attached ? "Attached items are counted in their own category; they add to this resource here only." : "", hint,
        "Formulas and price sources: Generate report."])));
    return box;
  }

  // ---- the other tabs

  function timeTab(d, data, name) {
    var demo = isDemoResource(data);
    return h("div", { class: "tab-body" },
      overTimeBox("res", "Estimate of " + name + " over time", function () { return { data: d.hist, err: d.histErr, loading: !d.hist && !d.histErr }; }),
      h("div", { class: "tab-foot" }, h("span", { class: "hint", text: demo ? DEMO_HISTORY : "One point per stored scan, at today's exchange rate." })));
  }

  function isDemoResource(data) {
    var r = (data && data.resource) || {};
    return r.provider === "demo" || (!!data.account_name && accountsOf().some(function (x) { return x.provider === "demo" && x.name === data.account_name; }));
  }

  function usageTab(r) {
    var u = r.usage;
    var uv = usageView(u);
    var ul = h("ul", { class: "meters", "aria-label": "Utilisation" });
    var num = function (v) { return typeof v === "number" && isFinite(v); };
    if (num(u.cpu_avg)) append(ul, meter("CPU average", u.cpu_avg));
    if (num(u.cpu_p99)) append(ul, meter("CPU p99.5 of hourly peaks", u.cpu_p99));
    if (num(u.cpu_max)) append(ul, meter("CPU peak", u.cpu_max));
    var rest = uv.pairs.filter(function (p) { return p[1] && !/^CPU/.test(p[0]); });
    return h("div", { class: "tab-body" }, ul.firstChild ? ul : null, kv(rest),
      h("div", { class: "tab-foot" }, h("span", { class: "hint", text: uv.windows.join(" ") || "Measured." })));
  }

  // plainApprox drops the "≈" marks of converted amounts from a text; the Prices tab says it once in its footnote.
  function plainApprox(t) { return String(t || "").replace(/≈[\u00a0 ]?/g, ""); }

  function pricesTab(d) {
    var pv = pricesView(d);
    var body = [];
    var converted = false;
    pv.groups.forEach(function (g) {
      body.push(h("tbody", { class: g.key === "eu" || g.key === "eu-cloud" ? "eu-group" : null }, h("tr", { class: "group" }, h("th", { scope: "colgroup", colspan: "6", text: g.label })),
        g.rows.map(function (a) {
          // One plain number per cell: no bar, and the "≈" of a converted amount is said once in the footnote.
          var amtText = a.high ? rangeText(a.shown, a.high) : fmtMoney(a.shown || null);
          var diff = diffText(a);
          if (/≈/.test(amtText + diff)) converted = true;
          amtText = plainApprox(amtText); diff = plainApprox(diff);
          var eu = a.group === "eu" || a.group === "eu-cloud";
          return h("tr", { class: (a.current ? "now" : "") + (eu ? " eu" : "") || null, title: a.match || null },
            h("td", { class: "col-name", "data-label": "Option" }, optionName(a), a.current ? h("span", { class: "badge good", text: "now" }) : null,
              eu ? h("span", { class: "badge eu", text: "EU" }) : null,
              a.note && !eu ? h("span", { class: "sub", text: a.note }) : null,
              a.rough ? h("span", { class: "sub", text: "rough: a managed price scaled to the size" }) : null,
              a.current && a.group !== "now" && d.monthly && a.shown && a.shown.micro !== d.monthly.micro ? h("span", { class: "sub", text: "the " + (a.type ? "type or plan" : "option") + " alone, without the other lines" }) : null),
            h("td", { class: "r num", "data-label": "vCPU", text: a.vcpu > 0 ? fmtNumber(a.vcpu, 2) : "—" }),
            h("td", { class: "r num", "data-label": "Memory", text: memText(a.memory_gib) }),
            h("td", { class: "col-zone", "data-label": "Region", text: a.region || "" }),
            h("td", { class: "r amount", "data-label": "Per month" }, h("span", { class: "num amt", text: amtText })),
            h("td", { class: "r num diff " + (a.current ? "" : a.diff && a.diff.micro < 0 ? "down" : a.diff && a.diff.micro > 0 ? "up" : ""), "data-label": "vs now", text: diff }));
        })));
    });
    var table = h("table", { class: "table prices", id: "prices-table", "aria-label": "What runs now and what is near" },
      h("thead", null, h("tr", null, h("th", { scope: "col", text: "Option" }), h("th", { scope: "col", class: "r", text: "vCPU" }), h("th", { scope: "col", class: "r", text: "Memory" }),
        h("th", { scope: "col", text: "Region" }), h("th", { scope: "col", class: "r", text: "Per month" }), h("th", { scope: "col", class: "r", text: "vs now" }))), body);
    var foot = h("div", { class: "tab-foot" }, h("span", { class: "hint", text: "List prices per month, before discounts. Missing prices are left out." +
      (converted ? " Amounts in other currencies are converted at the ECB reference rate, so they are approximate." : "") }));
    if (pv.compare || pv.others || pv.eu) {
      var side = pv.compare ? ", excluding VAT; the AWS side is the compared part (" + (pv.compare.what || "") + ")."
        : pv.others ? ", excluding VAT; same vCPU and memory, or the same size of storage (" + (pv.others.what || "") + ")." : ", nearest size.";
      append(foot, h("span", { class: "hint", id: "eu-foot" }, "EU prices from the ", h("a", { href: EU_PRICES_HREF, target: "_blank", rel: "noopener noreferrer", text: "EU Cloud Price Index" }),
        ", " + EU_INDEX_DATE + " (CC BY 4.0)" + side));
    }
    if (pv.eu && !pv.compare && !pv.others) append(foot, h("span", { class: "hint move" }, "Planning a move? ", h("a", { href: MOVEINFRA_HREF, target: "_blank", rel: "noopener noreferrer", text: "moveinfra.eu" })));
    return h("div", { class: "tab-body" }, h("h3", { class: "tab-title", text: "What runs now and what is near" }), h("div", { class: "tablecard flat" }, table), foot);
  }

  // optionName is the name of an option of the Prices tab: an EU-cloud basket by its provider, its plan under it.
  function optionName(a) {
    var label = a.label || a.type || "";
    if ((a.group === "eu-cloud" || a.group === "eu" || a.group === "others") && a.type && label !== a.type && label.slice(-a.type.length - 1) === " " + a.type) {
      return h("span", { class: "opt" }, h("span", { class: "nm", text: label.slice(0, -a.type.length - 1) }), h("span", { class: "sub mono", text: a.type }));
    }
    return h("span", { class: "nm", text: label });
  }

  var EU_PRICES_HREF = "https://moveinfra.eu/eu-cloud-prices/";
  var EU_INDEX_DATE = "2026-11-21"; // the date of the copy of the index built into CostMap (internal/eucompare)
  var MOVEINFRA_HREF = "https://moveinfra.eu/";

  function findingsTab(d) {
    var r = d.resource || {};
    var box = h("div", { class: "tab-body" });
    var list = r.findings || [];
    if (list.length) {
      var ul = h("ul", { class: "fcards" });
      list.forEach(function (f, i) { append(ul, findingCard(f, (d.savings || [])[i])); });
      append(box, ul, h("div", { class: "tab-foot" }, h("span", { class: "hint", text: "Rules only, no AI. Savings at list price." })));
    }
    return box;
  }

  // aiTab holds the AI review of the resource on its own tab.
  function aiTab(d) {
    return append(h("div", { class: "tab-body" }), aiReview(d));
  }

  function findingCard(f, saving) {
    var m = saving || (f.saving_micro > 0 ? { micro: f.saving_micro, currency: f.currency } : null);
    return h("li", { class: "fcard" }, h("span", { class: "badge", text: f.badge || "finding" }),
      h("span", { class: "ev" }, h("span", { class: "sr-only", text: (f.title || "") + ". " }), f.evidence || f.title || ""),
      m && m.micro > 0 ? h("span", { class: "save" }, h("span", { class: "tile-label", text: "Possible saving: up to " }), h("span", { class: "num amt", text: fmtMoney(m) + (f.saving_kind === "upper" ? " (upper bound)" : "") })) : null,
);
  }

  // ---- the AI review of one resource: the advisor with its scope narrowed to the resource and its neighbours

  // aiState says what the AI review of the open resource can do: "example" (the static demo has a stored answer),
  // "locked" (the plan has no AI, or the static demo has no answer for it), "pro" (the open edition: the AI review is
  // part of CostMap Pro), "off" (no backend), "ready".
  function aiState() {
    if (STATIC) return ownValue((DEMO.index && DEMO.index.advice) || {}, S.detail.id) ? "example" : "locked";
    if (isOpen()) return "pro";
    var plan = (S.state && S.state.plan) || {};
    var adv = (S.state && S.state.advisor) || {};
    if (!plan.ai) return "locked";
    return adv.available ? "ready" : "off";
  }

  function aiReview(d) {
    var box = h("section", { class: "ai", id: "ai-review", "aria-labelledby": "ai-title" }, h("h3", { id: "ai-title", text: "AI review" }));
    var st = aiState(), a = S.ai;
    if (st === "pro") {
      append(box, h("p", { class: "locked", id: "ai-pro" }, icon("lock"), h("span", { text: "AI review is not part of the open edition." }), " ", proLink()));
      return box;
    }
    if (st === "locked") {
      append(box, h("p", { class: "locked" }, icon("lock"), h("span", { text: "AI review is part of CostMap Pro." }), " ",
        STATIC ? h("a", { href: "/costmap/#early-access", text: "Ask for CostMap Pro" }) : h("a", { href: "#/settings", text: "Enter a licence key" })));
      return box;
    }
    if (st === "off") { append(box, h("p", { class: "hint", text: "Not available: " + (((S.state || {}).advisor || {}).reason || "no AI backend is set up.") })); return box; }
    if (st === "example") {
      if (!a.example && !a.loading && !a.err) loadExample();
      if (a.err) append(box, h("p", { class: "hint", text: "The example could not be loaded." }));
      else if (!a.example) append(box, h("p", { class: "muted", role: "status", text: "Loading…" }));
      else {
        append(box, h("p", { class: "badge plain example", text: a.example.label || "Example answer on made-up demo data" }));
        renderAdvice(box, a.example.advice || {}, fmtDate(a.example.made));
      }
      return box;
    }
    if (a.asking) { append(box, h("p", { class: "muted", role: "status", text: "Asking…" })); return box; }
    if (a.advice) {
      renderAdvice(box, a.advice, S.tree ? fmtDate(S.tree.scan_time) : "");
      append(box, h("div", null, h("button", { type: "button", class: "btn small", id: "ai-again", text: "Ask again", on: { click: function () { S.ai = { id: S.detail.id }; renderTab(); } } })));
      return box;
    }
    if (!a.open) {
      append(box, h("p", { class: "hint", text: "Sends this resource and its attached items, after you see what is sent." }),
        h("div", null, h("button", { type: "button", class: "btn", id: "ai-ask", text: "Ask AI about this resource", on: { click: function () { a.open = true; loadAIPreview(); } } })));
      return box;
    }
    append(box, h("label", { class: "check" }, h("input", { type: "checkbox", id: "ai-include", name: "ai-include-names", checked: !!a.include, on: { change: function (e) { a.include = e.target.checked; loadAIPreview(); } } }),
      h("span", { text: "Include names" })));
    if (a.loading) append(box, h("p", { class: "muted", role: "status", text: "Preparing what would be sent…" }));
    else if (a.previewErr) append(box, h("p", { class: "notice err", role: "alert", text: "Could not prepare the request: " + a.previewErr.message }));
    else if (a.preview) {
      var p = a.preview;
      append(box, kv([["Goes to", p.destination], ["Model", p.model], ["Size", previewSize(p)], ["Cost", previewCost(p)], ["Names", p.redacted ? "replaced by placeholders" : "sent as they are"]]),
        h("details", { id: "ai-exact" }, h("summary", { text: "Show exactly what is sent" }), h("pre", { class: "code", tabindex: "0", text: p.payload || "" })),
        h("div", { class: "btnrow" }, h("button", { type: "button", class: "btn primary", id: "ai-send", text: "Send and ask", on: { click: runAIReview } }), h("span", { class: "hint", text: "Nothing is sent before this." })));
    }
    if (a.err) append(box, h("p", { class: "notice err", role: "alert", text: "No answer: " + a.err.message }));
    return box;
  }

  function renderAdvice(box, ad, date) {
    if (ad.summary) append(box, h("details", { class: "ai-summary" }, h("summary", { text: "Summary" }), h("p", { text: ad.summary })));
    (ad.items || []).forEach(function (it) { append(box, adviceItem(it)); });
    if (!(ad.items || []).length) append(box, h("p", { class: "muted", text: "No items." }));
    if (ad.dropped > 0) append(box, h("p", { class: "notice warn", text: plural(ad.dropped, "item was", "items were") + " removed: cited ids or numbers not in the scan." }));
    append(box, h("p", { class: "hint", text: ["Written by an AI model" + (date ? " on " + date : "") + ". Check before acting.", ad.model ? "Model " + ad.model : ""].filter(Boolean).join(" · ") }));
  }

  function loadExample() {
    var a = S.ai, id = S.detail.id;
    a.loading = true;
    api("GET", "/api/advisor/example?id=" + encodeURIComponent(id)).then(function (ex) { if (S.ai === a) a.example = ex || {}; }, function (err) { if (S.ai === a) a.err = err; }).then(function () {
      a.loading = false;
      if (S.ai === a && S.route.page === "resource") renderTab();
    });
  }

  function loadAIPreview() {
    var a = S.ai, id = S.detail.id;
    a.loading = true; a.previewErr = null; a.preview = null;
    renderTab();
    var redact = !a.include;
    api("GET", "/api/advisor/resource/preview?id=" + encodeURIComponent(id) + "&redact=" + (redact ? "true" : "false")).then(function (p) {
      if (S.ai === a && redact === !a.include) a.preview = p || {};
    }, function (err) { if (S.ai === a) a.previewErr = err; }).then(function () {
      a.loading = false;
      if (S.ai === a && S.route.page === "resource") renderTab();
    });
  }

  function runAIReview() {
    var a = S.ai;
    a.asking = true; a.err = null;
    renderTab();
    api("POST", "/api/advisor/resource", { id: S.detail.id, consent: true, redact: !a.include }).then(function (adv) { a.advice = adv || {}; }, function (err) { a.err = err; }).then(function () {
      a.asking = false;
      if (S.ai === a && S.route.page === "resource") renderTab();
      announce(a.err ? "No answer." : "The answer is ready.");
    });
  }

  // ---- the report: the written report of the resource, in a dialog, built from the same answers

  function reportDialog() {
    var dlg = $("report-dialog");
    if (dlg) return dlg;
    var copy = h("button", { type: "button", class: "btn small", id: "copy-report", text: "Copy report" });
    copy.addEventListener("click", function () { if (S.detail.report) copyText(reportText(S.detail.report), copy, "Copy report"); });
    var close = h("button", { type: "button", class: "btn small", id: "close-report", text: "Close" });
    dlg = h("dialog", { class: "report-dialog", id: "report-dialog", "aria-labelledby": "report-title" },
      h("div", { class: "dialog-head" }, h("h2", { id: "report-title", text: "Report" }), h("div", { class: "btnrow" }, copy, close)),
      h("div", { id: "report-body" }));
    close.addEventListener("click", function () { dlg.close(); });
    dlg.addEventListener("click", function (e) { if (e.target === dlg) dlg.close(); });
    document.body.appendChild(dlg);
    return dlg;
  }

  function openReport() {
    var dlg = reportDialog();
    renderReport();
    if (typeof dlg.showModal === "function") { if (!dlg.open) dlg.showModal(); } else dlg.setAttribute("open", "");
    $("copy-report").focus();
  }

  function closeReport() {
    var dlg = $("report-dialog");
    if (dlg && dlg.open) dlg.close();
  }

  function renderReport() {
    var host = $("report-body");
    if (!host || !S.detail.data) return;
    var notCovered = ((S.tree && S.tree.notes) || []).filter(function (n) { return n.indexOf(NOT_COVERED_PREFIX) === 0; })[0] || "";
    var rep = reportOf(S.detail.data, S.detail.hist || (S.detail.histErr ? { points: [] } : null), { now: now(), notCovered: notCovered });
    S.detail.report = rep;
    $("report-title").textContent = "Report: " + rep.title;
    clear(host);
    rep.sections.forEach(function (s) {
      var sec = h("section", { class: "rep", id: "report-" + s.id }, h("h3", { text: s.title }));
      if (s.items.length) append(sec, h("ul", null, s.items.map(function (t) { return h("li", { text: t }); })));
      if (s.lines && s.lines.length) append(sec, h("ol", { class: "replines" }, s.lines.map(function (t) { return h("li", { text: t }); })));
      append(host, sec);
    });
    append(host, h("p", { class: "hint", text: rep.foot }));
  }

  // ---- the page

  // renderTab draws the panel of the tab that is selected, and nothing else of the page.
  function renderTab() {
    var d = S.detail, data = d.data;
    var panel = $("tab-panel");
    if (!data || !panel) return;
    var r = data.resource || {};
    var t = panel.getAttribute("data-tab");
    var name = r.name || r.short_id || r.id || "Resource";
    timeCharts = [];
    laterCharts = [];
    var body = t === "time" ? timeTab(d, data, name) : t === "usage" ? usageTab(r) : t === "prices" ? pricesTab(data) : t === "findings" ? findingsTab(data) : t === "ai" ? aiTab(data) : costTab(data);
    replace(panel, body);
    requestAnimationFrame(drawOverTime);
  }

  // selectTab shows another tab, keeps it in the address (so that a reload keeps it) and moves the focus to it when
  // the keyboard chose it.
  function selectTab(t, focus) {
    var tabs = document.querySelectorAll("#res-tabs [role=tab]");
    for (var i = 0; i < tabs.length; i++) {
      var on = tabs[i].getAttribute("data-tab") === t;
      tabs[i].setAttribute("aria-selected", String(on));
      tabs[i].tabIndex = on ? 0 : -1;
      if (on && focus) tabs[i].focus();
    }
    var panel = $("tab-panel");
    panel.setAttribute("data-tab", t);
    panel.setAttribute("aria-labelledby", "tab-" + t);
    var p = Object.assign({}, S.route.params || {});
    if (t === "cost") delete p.tab; else p.tab = t;
    setParams(p);
    showSelectedTab();
    renderTab();
  }

  function tabList(tabs, current, r) {
    var names = {};
    TABS.forEach(function (x) { names[x[0]] = x[1]; });
    var list = h("div", { class: "tabs", role: "tablist", id: "res-tabs", "aria-label": "Views of this resource" });
    tabs.forEach(function (t) {
      var count = t === "findings" && (r.findings || []).length ? (r.findings || []).length : null;
      var b = h("button", { type: "button", role: "tab", id: "tab-" + t, "data-tab": t, "aria-controls": "tab-panel", "aria-selected": String(t === current), tabindex: t === current ? "0" : "-1" },
        names[t], count ? h("span", { class: "tab-count num", text: String(count) }) : null);
      b.addEventListener("click", function () { selectTab(t, false); });
      append(list, b);
    });
    list.addEventListener("keydown", function (e) {
      var i = tabs.indexOf($("tab-panel").getAttribute("data-tab"));
      var next = e.key === "ArrowRight" ? (i + 1) % tabs.length : e.key === "ArrowLeft" ? (i - 1 + tabs.length) % tabs.length : e.key === "Home" ? 0 : e.key === "End" ? tabs.length - 1 : -1;
      if (next < 0) return;
      e.preventDefault();
      selectTab(tabs[next], true);
    });
    return list;
  }

  PAGES.resource = function () {
    var d = S.detail;
    var screen = h("div", { class: "page" });
    if (d.err) {
      append(screen, pageHead("Resource", ""), h("p", { class: "notice err", role: "alert", text: "Could not load this resource: " + d.err.message }),
        h("p", null, h("a", { class: "btn", href: "#/", text: "All accounts" })));
      replace($("main"), screen);
      return;
    }
    if (!d.data) {
      append(screen, pageHead("Resource", ""), h("p", { class: "muted", role: "status", text: "Loading…" }));
      replace($("main"), screen);
      return;
    }
    var data = d.data, r = data.resource || {};
    var name = r.name || r.short_id || r.id || "Resource";
    var st = aiState();
    var tabs = tabsFor(data, st === "ready" || st === "example");
    var tab = pickTab((S.route.params || {}).tab, tabs);
    var head = h("div", { class: "res-head" },
      h("div", { class: "res-title" }, h("h1", { tabindex: "-1", id: "page-title", text: name }), statePill(r.state)),
      h("button", { type: "button", class: "btn", id: "report-btn", text: "Generate report", "aria-haspopup": "dialog", on: { click: openReport } }),
      h("p", { class: "hint res-sub", text: [r.kind_label, r.short_id && r.short_id !== name ? r.short_id : "", data.account_name].filter(Boolean).join(" · ") }));
    var panel = h("div", { class: "tabpanel", role: "tabpanel", id: "tab-panel", "data-tab": tab, "aria-labelledby": "tab-" + tab, tabindex: "0" });
    append(screen, head, resourceTiles(data),
      h("div", { class: "res-grid" }, h("div", { class: "res-main card" }, tabList(tabs, tab, r), panel), factsPanel(data)));
    replace($("main"), screen);
    showSelectedTab();
    renderTab();
    renderReport();
  };

  // showSelectedTab scrolls the tab strip (it scrolls sideways on a phone) so that the selected tab is in view.
  function showSelectedTab() {
    var list = $("res-tabs"), tab = list && list.querySelector("[aria-selected=true]");
    if (!tab || list.scrollWidth <= list.clientWidth) return;
    list.scrollLeft = Math.max(0, tab.offsetLeft - list.offsetLeft - 24);
  }

  /* ------------------------------------------------------------------ findings, not priced, not scanned, billed but gone */

  // checkedLists shows which rules had the data they need in the scans that are shown ("checked") and which did
  // not ("not_checked" of GET /api/findings, with the number of resources and the reason). A rule that could not
  // run is never shown as "nothing found".
  function checkedLists(data) {
    var checked = (data && data.checked) || [], notChecked = (data && data.not_checked) || [];
    if (!checked.length && !notChecked.length) return null;
    var box = h("details", { class: "card rules", id: "rules" }, h("summary", null, h("h2", { text: "Rules: " + checked.length + " checked" + (notChecked.length ? ", " + notChecked.length + " not checked" : "") })));
    var list = function (title, items) {
      if (!items.length) return;
      var ul = h("ul", { class: "stack hint" });
      items.forEach(function (c) { ul.appendChild(h("li", { text: c })); });
      append(box, h("h3", { text: title }), ul);
    };
    list("Checked", checked);
    list("Not checked", notChecked);
    return box;
  }

  // savingBar is a thin bar under a possible saving: its length against the largest saving of the list, hatched
  // when the saving is only an upper bound. The amount stands as text above it.
  function savingBar(m, max, upper) {
    var s = svg("svg", { class: "pricebar save", width: "100%", height: 6, "aria-hidden": "true", focusable: "false" });
    if (!m || !(max > 0) || !(m.micro > 0)) return s;
    if (!upper) return barMark(s, Math.max(m.micro / max, 0.01), 0, 6, "pb");
    var rect = svg("rect", { x: 0, y: 0, height: 6, rx: 3, width: (Math.max(m.micro / max, 0.01) * 100).toFixed(2) + "%" });
    rect.style.fill = hatch(s);
    s.appendChild(rect);
    return s;
  }

  function simpleTable(label, cols, rows) {
    return h("div", { class: "card tablecard" }, h("table", { class: "table", "aria-label": label },
      h("thead", null, h("tr", null, cols.map(function (c) { return h("th", { scope: "col", class: c[1] || null, text: c[0] }); }))),
      h("tbody", null, rows)));
  }

  PAGES.findings = function () {
    var scope = scopeAccount();
    var a = scope ? accountById(scope) : null;
    var f = S.findings;
    var screen = h("div", { class: "page" }, pageHead("Findings", a ? a.name || a.id : "All accounts"));
    if (S.state && S.state.settings && S.state.settings.metrics === "off") append(screen, h("p", { class: "notice warn", text: "Findings need metrics. Metrics are off in Settings." }));
    if (f.loading && !f.data) append(screen, h("p", { class: "muted", role: "status", text: "Loading findings…" }));
    else if (f.err) append(screen, h("div", { class: "notice err", role: "alert", text: "Could not load findings: " + f.err.message }), h("div", null, h("button", { type: "button", class: "btn", text: "Try again", on: { click: loadFindings } })));
    else if (f.data) {
      var rows = (f.data.findings || []).filter(function (row) { return !a || row.account_name === a.name; });
      if (!rows.length) {
        var scanned = a ? validTime(a.last_scan) !== null : hasScan();
        append(screen, emptyState(scanned ? "No findings." : "No scan yet.", scanned ? "" : "Findings appear after the first scan."));
      } else {
        // One total, or one per currency when each account is shown in its own currency (saving_totals). The
        // total covers all accounts, so the page of one account names it as that.
        var savings = f.data.saving_totals && f.data.saving_totals.length ? f.data.saving_totals : f.data.saving_total ? [f.data.saving_total] : [];
        var ftiles = h("div", { class: "tiles" }, tile("Findings", fmtNumber(rows.length, 0), "rules only, no AI", "tile-findings", "hero"));
        if (savings.length && !a) append(ftiles, tile("Possible saving", "up to " + fmtMoneyList(savings), "per month", "tile-saving"));
        append(ftiles, about("About savings", ["Possible savings are estimates at list prices, before discounts, credits and taxes.", "The total counts " + SAVING_TOTAL_NOTE + ".", a ? "The saving total is on the overview of all accounts." : ""]));
        append(screen, ftiles);
        var maxSaving = 0;
        rows.forEach(function (row) { if (row.saving && row.saving.micro > maxSaving && (!savings[0] || row.saving.currency === savings[0].currency)) maxSaving = row.saving.micro; });
        var body = rows.map(function (row) {
          var fi = row.finding || {};
          var saving = row.saving ? "up to " + fmtMoney(row.saving) + (fi.saving_kind === "upper" ? " (upper bound)" : "") : "—";
          return h("tr", null,
            h("td", { class: "col-finding", "data-label": "Finding" }, h("span", { class: "badge", title: fi.title || null, text: fi.badge || "finding" }), h("span", { class: "sr-only", text: " " + (fi.title || "") })),
            h("td", { "data-label": "Resource" }, h("a", { class: "nm", href: href("resource", row.resource_id), text: row.name || row.resource_id }), h("span", { class: "sub", text: [row.kind_label, row.region, a ? "" : row.account_name].filter(Boolean).join(" · ") })),
            h("td", { "data-label": "Evidence", text: fi.evidence || "" }),
            // The amount and the basis word of the resource's row in the tree, as the server sends them.
            h("td", { class: "r", "data-label": "Per month" }, h("span", { class: "num amt", text: fmtMoney(row.monthly) }), row.basis ? h("span", { class: "sub", text: basisWord(row.basis) }) : null),
            h("td", { class: "r", "data-label": "Possible saving" }, h("span", { class: "num amt", text: saving }), savingBar(row.saving, maxSaving, fi.saving_kind === "upper")));
        });
        append(screen, simpleTable("Findings", [["Finding"], ["Resource"], ["Evidence"], ["Per month", "r"], ["Possible saving", "r"]], body));
      }
      append(screen, checkedLists(f.data));
    }
    replace($("main"), screen);
  };

  PAGES.notpriced = function () {
    var scope = scopeAccount();
    var a = scope ? accountById(scope) : null;
    var screen = h("div", { class: "page" }, pageHead("Not priced", a ? a.name || a.id : "All accounts"));
    var wait = loadingOrError();
    if (wait) { append(screen, wait); replace($("main"), screen); return; }
    append(screen, h("p", { class: "hint", text: "No usable price: a dash, never a zero, and in no total." }));
    var rows = [];
    (S.tree.accounts || []).forEach(function (an) {
      if (scope && an.id !== "a:" + scope) return;
      (an.children || []).forEach(function (g) {
        if (g.kind !== "notpriced") return;
        (g.children || []).forEach(function (n) {
          rows.push(h("tr", null,
            h("td", { "data-label": "Name" }, n.resource ? h("a", { class: "nm", href: href("resource", n.resource), text: n.label || n.resource }) : h("span", { class: "nm", text: n.label }), n.sub ? h("span", { class: "sub mono", text: n.sub }) : null),
            h("td", { "data-label": "Type or plan", text: n.type || "" }),
            h("td", { "data-label": "Zone", text: n.zone || "" }),
            scope ? null : h("td", { "data-label": "Account", text: an.label }),
            h("td", { "data-label": "Reason", text: n.note || "" }),
            h("td", { class: "r", "data-label": "Per month" }, h("span", { class: "num amt", text: n.up_to ? "up to " + fmtMoney(n.up_to) : "—" }))));
        });
      });
    });
    if (!rows.length) append(screen, emptyState("Every resource found has a price.", ""));
    else append(screen, simpleTable("Resources that are not priced", [["Name"], ["Type or plan"], ["Zone"]].concat(scope ? [] : [["Account"]]).concat([["Reason"], ["Per month", "r"]]), rows));
    replace($("main"), screen);
  };

  PAGES.notscanned = function () {
    var scope = scopeAccount();
    var a = scope ? accountById(scope) : null;
    var g = S.gaps;
    var screen = h("div", { class: "page" }, pageHead("Not scanned", a ? a.name || a.id : "All accounts"),
      h("p", { class: "hint", text: "What the scan could not read. Totals above it read “at least”, unless information only." }));
    if (g.loading && !g.data) append(screen, h("p", { class: "muted", role: "status", text: "Loading…" }));
    else if (g.err) append(screen, h("p", { class: "notice err", role: "alert", text: "Could not load the list: " + g.err.message }));
    else if (g.data) {
      var gaps = (g.data.gaps || []).filter(function (x) { return !a || x.account_name === a.name; });
      if (!gaps.length) append(screen, emptyState("Every call of the last scan succeeded.", ""));
      else append(screen, simpleTable("Not scanned", [["Scope"], ["Status"]].concat(a ? [] : [["Account"]]).concat([["What happened"]]), gaps.map(function (x) {
        return h("tr", null, h("td", { class: "mono", "data-label": "Scope", text: x.scope || "" }), h("td", { "data-label": "Status" }, h("span", { class: "badge " + gapBadgeClass(x.status), text: gapWord(x.status) })),
          a ? null : h("td", { "data-label": "Account", text: x.account_name || "" }), h("td", { "data-label": "What happened" }, linkText(x.message || "")));
      })));
      var notes = (g.data.notes || []).filter(function (n) { return !a || n.indexOf(a.name + ": ") === 0 || !accountsOf().some(function (o) { return n.indexOf(o.name + ": ") === 0; }); });
      if (notes.length) {
        var ul = h("ul", { class: "stack hint" });
        notes.forEach(function (n) { ul.appendChild(h("li", { text: n })); });
        append(screen, h("section", { class: "card" }, h("h2", { text: "Notes" }), ul));
      }
    }
    replace($("main"), screen);
  };

  PAGES.unseen = function () {
    var scope = scopeAccount();
    var a = scope ? accountById(scope) : null;
    var screen = h("div", { class: "page" }, pageHead("Billed, no longer present", a ? a.name || a.id : "All accounts"));
    var wait = loadingOrError();
    if (wait) { append(screen, wait); replace($("main"), screen); return; }
    var node = accountNode(S.tree, scope);
    var groups = ((node && node.children) || []).filter(function (c) { return c.kind === "unseen" && c.children; });
    if (!groups.length) append(screen, emptyState("Nothing billed without a resource.", ""));
    groups.forEach(function (gr) {
      append(screen, h("h2", { text: gr.label }), simpleTable(gr.label, [["Entry"], ["What the provider says"], ["Billed so far", "r"]], gr.children.map(function (n) {
        return h("tr", null, h("td", { "data-label": "Entry" }, h("span", { class: "nm", text: n.label }), n.sub && n.sub !== n.label ? h("span", { class: "sub mono", text: n.sub }) : null),
          h("td", { "data-label": "What the provider says", text: n.note || "" }), h("td", { class: "r", "data-label": "Billed so far" }, h("span", { class: "num amt", text: n.billed ? fmtMoney(n.billed) : "—" })));
      })));
    });
    append(screen, h("p", { class: "hint", text: "Billed by the provider; never added to the estimate." }));
    replace($("main"), screen);
  };
  /* ------------------------------------------------------------------ scan progress */

  function scanAccount(id) {
    var sc = S.scan;
    if (!sc.accounts[id]) { sc.accounts[id] = { regions: {}, order: [], status: "", message: "", resources: 0, gaps: 0, total: 0 }; sc.order.push(id); }
    return sc.accounts[id];
  }

  function onProgress(ev) {
    var sc = S.scan;
    if (!sc.running && !sc.started) { sc.accounts = {}; sc.order = []; }
    sc.started = false;
    sc.running = true; sc.finished = ""; sc.outcome = "";
    var a = scanAccount(ev.account_id || "");
    // A provider that knows the number of its steps up front says so on its events.
    if (typeof ev.total === "number" && ev.total > 0) a.total = ev.total;
    // The first event of an account ("queued") has no scope: it announces the account and is not a step.
    if (!ev.scope) { queueScanRender(); return; }
    var s = splitScope(ev.scope);
    if (!a.regions[s.region]) { a.regions[s.region] = { steps: {}, order: [], open: false }; a.order.push(s.region); }
    var rg = a.regions[s.region];
    if (!rg.steps[s.service]) rg.order.push(s.service);
    rg.steps[s.service] = { status: ev.status || "", count: ev.count || 0, message: ev.message || "" };
    if (ev.status === "denied" || ev.status === "failed") rg.open = true;
    queueScanRender();
  }

  function onAccountEvent(ev) {
    var a = scanAccount(ev.account_id || "");
    a.status = ev.status || ""; a.message = ev.message || ""; a.resources = ev.resources || 0; a.gaps = ev.gaps || 0;
    if (ev.account_id) S.lastStatus[ev.account_id] = isCancelled(a) ? "cancelled" : a.status;
    queueScanRender();
    refreshAll();
  }

  function onIdle() {
    var sc = S.scan;
    var was = sc.running;
    sc.running = false; sc.started = false;
    if (was) {
      var out = scanOutcome(sc);
      sc.finished = out.text; sc.outcome = out.kind;
      announce(sc.finished);
      refreshAll();
    }
    queueScanRender();
  }

  var scanQueued = false;
  function queueScanRender() {
    if (scanQueued) return;
    scanQueued = true;
    requestAnimationFrame(function () {
      scanQueued = false;
      if (S.dead || !S.state) return;
      renderRail(); renderHeader();
      if (S.route.page === "scan") renderPage();
    });
  }

  function connectEvents() {
    if (typeof EventSource !== "function") return;
    var es = S.es = new EventSource("/api/events");
    var parse = function (e) { try { return JSON.parse(e.data) || {}; } catch (x) { return {}; } };
    es.addEventListener("progress", function (e) { onProgress(parse(e)); });
    es.addEventListener("account", function (e) { onAccountEvent(parse(e)); });
    es.addEventListener("idle", function () { onIdle(); });
    es.onopen = function () { if (S.scan.lost) { S.scan.lost = false; queueScanRender(); } };
    es.onerror = function () { if (!S.scan.lost) { S.scan.lost = true; queueScanRender(); } };
  }

  function scanCard(id, name) {
    var a = S.scan.accounts[id];
    var total = 0, finished = 0, found = 0;
    // "3 of 7 services" only when 7 is final: every step of the account is known.
    var seenSteps = a.order.reduce(function (sum, rname) { return sum + a.regions[rname].order.length; }, 0);
    var final = stepsFinal(a.status, a.total, seenSteps);
    var card = h("div", { class: "card scan-acct" });
    var regions = [], latest = "";
    a.order.forEach(function (rname) {
      var rg = a.regions[rname];
      var done = 0, problems = 0, scanning = false, count = 0;
      var steps = h("ul", { class: "steps" });
      rg.order.forEach(function (sname) {
        var st = rg.steps[sname];
        if (isFinal(st.status)) done++;
        if (st.status === "denied" || st.status === "failed") problems++;
        if (st.status === "scanning") scanning = true;
        count += st.count || 0;
        var label = st.status === "done" ? "done (" + fmtNumber(st.count, 0) + ")" : st.status;
        var li = h("li", null, h("span", { class: "mono", text: sname || rname }), h("span", { class: "st " + st.status, text: label }));
        if (st.message) append(li, h("span", { class: "msg" + (st.status === "denied" || st.status === "failed" ? "" : " soft") }, linkText(st.message)));
        steps.appendChild(li);
      });
      total += rg.order.length; finished += done; found += count;
      var line = regionLine(rname, done, rg.order.length, final);
      if (scanning) latest = line;
      var status = scanning ? "scanning" : problems ? plural(problems, "problem", "problems") : done === rg.order.length ? "done (" + fmtNumber(count, 0) + ")" : "queued";
      regions.push(h("details", { class: "region", open: rg.open, on: { toggle: function (e) { rg.open = e.target.open; } } },
        h("summary", null, h("span", { class: "mono", text: line }), h("span", { class: "st " + (scanning ? "scanning" : problems ? "failed" : ""), text: status })), steps));
    });
    var cancelled = isCancelled(a);
    var failed = a.status === "failed" && !cancelled;
    append(card, h("div", { class: "ahead" }, h("h2", { text: name }), h("span", { class: "st " + (failed ? "failed" : a.status || !a.order.length ? "" : "scanning"), text: accountState(a) })));
    // A share of the work is shown only against a total that is known: the provider's own, stated up front.
    // Otherwise the bar is indeterminate until the account's scan ends, never "nearly full" of a total that grows.
    var stepsLine = scanStepsLine(finished, total, found, a.status, cancelled, a.total);
    var bar = scanBar(finished, a.status, cancelled, a.total, total);
    var label = "Progress of " + name;
    if (bar.mode === "known" || bar.mode === "done") {
      var fill = h("i");
      fill.style.width = (bar.mode === "done" ? 100 : Math.round(bar.now / bar.max * 100)) + "%";
      append(card, h("div", { class: "progress", role: "progressbar", "aria-label": label, "aria-valuemin": "0",
        "aria-valuemax": String(bar.mode === "done" ? 1 : bar.max), "aria-valuenow": String(bar.mode === "done" ? 1 : bar.now), "aria-valuetext": stepsLine }, fill));
    } else if (bar.mode === "unknown") {
      append(card, h("div", { class: "progress indeterminate", role: "progressbar", "aria-label": label, "aria-valuetext": stepsLine }, h("i")));
    } else if (bar.mode === "waiting") {
      append(card, h("div", { class: "progress", role: "progressbar", "aria-label": label, "aria-valuetext": stepsLine }));
    }
    append(card, h("p", { class: "hint", text: stepsLine }));
    if (cancelled) append(card, h("p", { class: "notice", text: "Scan cancelled. Nothing new was saved for this account." }));
    else if (a.message) append(card, h("p", { class: "notice" + (failed ? " err" : ""), text: a.message }));
    append(card, regions);
    return { card: card, latest: latest };
  }

  PAGES.scan = function () {
    var sc = S.scan;
    var scope = scopeAccount();
    var acct = scope ? accountById(scope) : null;
    var keepFocus = document.activeElement && document.activeElement.id;
    var screen = h("div", { class: "page narrow" }, pageHead("Scan", acct ? acct.name || acct.id : "All accounts"));
    if (sc.lost) append(screen, h("p", { class: "notice err", role: "alert", text: "The connection to CostMap was lost. Progress will continue here when it is back." }));
    if (accountsOf().length === 0) {
      append(screen, emptyState("Connect an account first.", "", h("a", { class: "btn primary", href: "#/add", text: "Add an account" })));
      replace($("main"), screen);
      return;
    }
    var running = anyScanning();
    var bar = h("div", { class: "btnrow" });
    if (running) append(bar, h("button", { type: "button", id: "scan-cancel", class: "btn danger", text: "Cancel", on: { click: function () {
      api("POST", "/api/scan/cancel", {}).then(function () { announce("Cancelling the scan."); }, function (err) { showBanner("Could not cancel: " + err.message); }); } } }));
    else if (acct) append(bar, h("button", { type: "button", id: "scan-start", class: "btn primary", disabled: acct.locked, text: validTime(acct.last_scan) !== null ? "Rescan this account" : "Scan this account", on: { click: function () { startScan([acct.id]); } } }));
    else append(bar, h("button", { type: "button", id: "scan-start", class: "btn primary", text: hasScan() ? "Scan all accounts again" : "Scan all accounts", on: { click: function () { startScan(); } } }));
    if (!running && (acct ? validTime(acct.last_scan) !== null : hasScan())) append(bar, h("a", { class: "btn", href: acct ? href("overview", acct.id) : "#/", text: "Show costs" }));
    append(screen, bar);
    if (acct && acct.locked) append(screen, h("p", { class: "notice warn", text: "This account is over the plan limit: not scanned. " + limitLine() }));
    if (sc.finished) append(screen, h("p", { class: "notice" + (sc.outcome === "gaps" ? " warn" : sc.outcome === "ok" ? " ok" : ""), role: "status", text: sc.finished }));
    var names = {};
    accountsOf().forEach(function (a) { names[a.id] = a.name || a.id; });
    var order = sc.order.filter(function (id) { return !acct || id === acct.id; });
    if (!order.length) {
      append(screen, h("p", { class: "muted", role: "status", text: running ? "Scanning… waiting for the first step." : "Read-only: List, Describe and Get calls only." }));
      var ul = h("ul", { class: "card stack acct-facts" });
      (acct ? [acct] : accountsOf()).forEach(function (a) { append(ul, h("li", null, h("strong", { text: a.name || a.id }), h("span", { class: "hint", text: " " + accountFacts(a, now(), STATIC).join(" · ") }))); });
      append(screen, ul);
      replace($("main"), screen);
      return;
    }
    var latest = "";
    order.forEach(function (id) {
      var c = scanCard(id, names[id] || id || "Account");
      if (c.latest) latest = c.latest;
      append(screen, c.card);
    });
    if (running && latest) screen.insertBefore(h("p", { class: "muted", role: "status", text: latest }), screen.children[2] || null);
    replace($("main"), screen);
    if (keepFocus && $(keepFocus)) $(keepFocus).focus();
  };

  /* ------------------------------------------------------------------ add an account */

  function atLimit() {
    var plan = (S.state && S.state.plan) || {};
    var counted = accountsOf().filter(function (a) { return a.provider !== "demo"; }).length;
    return typeof plan.max_accounts === "number" && counted >= plan.max_accounts;
  }

  // accountsWord writes a number of accounts: "1 account", "2 accounts".
  function accountsWord(n) { return n === 1 ? "1 account" : n + " accounts"; }

  function planLine() {
    var plan = (S.state && S.state.plan) || {};
    if (isOpen()) return "Open edition: " + accountsWord(plan.max_accounts) + ".";
    if (plan.name === "pro") return "CostMap Pro: up to " + accountsWord(plan.max_accounts) + ".";
    return "Free: " + accountsWord(plan.max_accounts) + ".";
  }

  var NEXT_ACCOUNT = { 1: "A second account", 2: "A third account" };

  function limitLine() {
    var plan = (S.state && S.state.plan) || {};
    if (isOpen()) return "More accounts are available in CostMap Pro (the official build).";
    if (plan.name !== "pro" && NEXT_ACCOUNT[plan.max_accounts]) return NEXT_ACCOUNT[plan.max_accounts] + " needs CostMap Pro.";
    return "This plan allows " + accountsWord(plan.max_accounts) + ".";
  }

  // addAccount connects the account and starts its first scan; the page then shows the progress of that scan.
  // checkGate makes "Add and scan" work before "Check access" was pressed: the add runs the check first and goes on
  // when it passes. checked() tells whether the current values passed; ok() and failed() are called by the check.
  function checkGate(form, check) {
    var g = { ok: false, pending: false };
    g.reset = function () { g.ok = false; };
    g.passed = function () { g.ok = true; if (g.pending) { g.pending = false; form.requestSubmit(); } };
    g.failed = function () { g.pending = false; };
    g.needCheck = function () { if (g.ok) return false; g.pending = true; check.click(); return true; };
    return g;
  }

  function addAccount(body, resultEl, button) {
    button.disabled = true;
    replace(resultEl, h("p", { class: "muted", role: "status", text: "Connecting…" }));
    return api("POST", "/api/accounts", body).then(function (res) {
      var acct = (res && res.account) || {};
      replace(resultEl, h("p", { class: "notice ok", role: "status", text: "Connected " + (acct.name || body.name || "the account") + ". Starting the first scan…" }));
      return loadState().then(function () { loadTree(); return acct.id ? startScan([acct.id]) : null; }).then(function () { return acct; });
    }, function (err) {
      button.disabled = false;
      // A refusal carries its own reason (the plan limit, or the licence server's answer); show it as it came.
      var text = err.code === "license_required" ? (err.message || limitLine() + limitAction()) : "Could not connect: " + err.message;
      replace(resultEl, h("p", { class: "notice err", role: "alert", text: text }));
      return null;
    });
  }

  function step(n, title) {
    var li = h("li", { class: "step" }, h("span", { class: "step-no", "aria-hidden": "true", text: String(n) }), h("div", { class: "step-body" }, h("h2", null, h("span", { class: "sr-only", text: "Step " + n + ": " }), title)));
    var body = li.lastChild;
    for (var i = 2; i < arguments.length; i++) appendOne(body, arguments[i]);
    return li;
  }

  function identityBox(id, boxId, what) {
    var box = h("div", { class: "notice ok", role: "status", id: boxId || null }, h("strong", { text: "Access works. " }), (what || "Account") + " " + ((id && id.cloud_id) || "unknown") + (id && id.detail ? " · " + id.detail : ""));
    if (id && id.principal) append(box, h("div", { class: "who", text: "Signed in as " + id.principal }));
    ((id && id.warnings) || []).forEach(function (w) { append(box, h("div", { class: "hint" }, linkText(w))); });
    return box;
  }

  // The IAM policy and the Google custom role come from one request. Their blocks are filled in place when it
  // answers, so that the page is not drawn again: a new rendering would empty a form the user is filling in.
  function policyContent(kind) {
    var c = S.add;
    if (c.policyErr) return h("p", { class: "notice err", role: "alert", text: "Could not load the " + (kind === "gcp" ? "role" : "policy") + ": " + c.policyErr.message });
    if (c.policy == null) return h("p", { class: "muted", role: "status", text: kind === "gcp" ? "Loading the role…" : "Loading the policy…" });
    if (kind === "gcp") {
      if (!c.gcpPerms) return h("p", { class: "hint", text: "The role is in docs/gcp-permissions.json of the CostMap source." });
      return codeBlock("gcp-perms-text", "Custom role (JSON)", c.gcpPerms, "Copy role");
    }
    return codeBlock("policy-text", "IAM policy (JSON)", c.policy, "Copy policy");
  }

  function policySlot(kind) {
    var c = S.add;
    if (c.policy == null && !c.policyErr && !c.policyLoading) {
      c.policyLoading = true;
      api("GET", "/api/policy").then(function (d) { c.policy = (d && d.policy) || ""; c.gcpPerms = (d && d.gcp_permissions) || ""; }, function (err) { c.policyErr = err; }).then(function () {
        c.policyLoading = false;
        Array.prototype.forEach.call(document.querySelectorAll(".policy-slot"), function (el) { replace(el, policyContent(el.getAttribute("data-kind"))); });
      });
    }
    return h("div", { class: "policy-slot", "data-kind": kind }, policyContent(kind));
  }

  function policyBlock() { return policySlot("aws"); }

  // gcpPermsBlock is the custom role of docs/gcp-permissions.json, from the same answer as the AWS policy.
  function gcpPermsBlock() { return policySlot("gcp"); }

  // gcpRequest is the body of POST /api/accounts/check and /api/accounts for Google Cloud, from the values of the
  // form: trimmed, and the optional fields left out when empty. problem names what is missing ("" when nothing).
  function gcpRequest(v) {
    v = v || {};
    var body = { provider: "gcp", gcp_project: String(v.project || "").trim() };
    var key = String(v.key || "").trim(), quota = String(v.quota || "").trim(), name = String(v.name || "").trim();
    if (key) body.gcp_credentials = key;
    if (quota) body.gcp_quota_project = quota;
    if (v.withName) body.name = name || body.gcp_project;
    var problem = "";
    if (!body.gcp_project) problem = "Enter the project id first.";
    else if (!/^([a-z0-9][a-z0-9.-]*[a-z0-9]:)?[a-z][a-z0-9-]{4,28}[a-z0-9]$/.test(body.gcp_project)) problem = "A project id has 6 to 30 lowercase letters, digits and hyphens, for example example-project-123456.";
    else if (quota && !/^([a-z0-9][a-z0-9.-]*[a-z0-9]:)?[a-z][a-z0-9-]{4,28}[a-z0-9]$/.test(quota)) problem = "The quota project is a project id too, or leave it empty.";
    else if (key && !/^(\/|[A-Za-z]:[\\/])/.test(key)) problem = "Enter the full path of the key file, or leave it empty to use gcloud's sign-in.";
    return { body: body, problem: problem };
  }

  function gcpFlow() {
    var result = h("div", { id: "gcp-identity" }), addResult = h("div");
    var key = h("input", { class: "input", type: "text", id: "gcp-key", name: "gcp-key-file", autocomplete: "off", spellcheck: "false", placeholder: "/path/to/service-account-key.json" });
    var project = h("input", { class: "input", type: "text", id: "gcp-project", name: "gcp-project", autocomplete: "off", spellcheck: "false", maxlength: "100", placeholder: "for example example-project-123456" });
    var quota = h("input", { class: "input", type: "text", id: "gcp-quota", name: "gcp-quota-project", autocomplete: "off", spellcheck: "false", maxlength: "100", placeholder: "the scanned project" });
    var name = h("input", { class: "input", type: "text", id: "gcp-name", name: "gcp-account-name", autocomplete: "off", maxlength: "60", placeholder: "for example prod-gcp" });
    var add = h("button", { type: "submit", id: "gcp-add", class: "btn primary", text: "Add and scan", disabled: atLimit() });
    var check = h("button", { type: "button", id: "gcp-check", class: "btn", text: "Check access" });
    function values(withName) { return { project: project.value, key: key.value, quota: quota.value, name: name.value, withName: withName }; }
    var gate;
    function reset() { gate.reset(); clear(result); }
    [key, project, quota].forEach(function (el) { el.addEventListener("input", reset); });
    // "Sign in with Google": CostMap runs "gcloud auth application-default login" (that one command) and reports
    // its state; when it is done, the access is checked again.
    var signin = h("button", { type: "button", id: "gcp-signin", class: "btn primary", text: "Sign in with Google" });
    var signStatusEl = h("div", { id: "gcp-signin-status", role: "status" });
    function showSignin(st) {
      st = st || {};
      S.add.gcpSignin = st; // kept, so that a new rendering of the page (the permissions arriving) shows it again
      var signStatus = $("gcp-signin-status") || signStatusEl;
      if (st.state === "running") replace(signStatus, h("p", { class: "notice", text: "A browser window opened. Finish the sign-in there; CostMap checks the access again when it is done." }));
      else if (st.state === "done") replace(signStatus, h("p", { class: "notice ok", text: st.message || "Signed in." }));
      else if (st.state === "missing") replace(signStatus, h("div", { class: "notice err", role: "alert" },
        h("p", { text: "The Google Cloud CLI (gcloud) is not installed. Install it, then sign in again, or run the command below in a terminal." }),
        h("p", null, h("a", { href: st.install_url || GCLOUD_INSTALL_URL, id: "gcp-install", target: "_blank", rel: "noopener noreferrer", text: "Install the Google Cloud CLI" }))));
      else if (st.state === "failed") replace(signStatus, h("p", { class: "notice err", role: "alert", text: st.message || "The sign-in failed." }));
      else clear(signStatus);
    }
    // One poll at a time, whatever rendering of the page started it; it updates the elements on the page now.
    function startPoll() {
      if (S.add.gcpPolling) return;
      S.add.gcpPolling = true;
      setTimeout(pollSignin, 2000);
    }
    function pollSignin() {
      var live = function (id, el) { return $(id) || el; };
      api("GET", "/api/gcp/login").then(function (st) {
        S.add.gcpPolling = false;
        showSignin(st);
        if (st && st.state === "running") { startPoll(); return; }
        live("gcp-signin", signin).disabled = false;
        if (st && st.state === "done") loadProjects(true);
      }, function (err) { S.add.gcpPolling = false; live("gcp-signin", signin).disabled = false; replace(live("gcp-signin-status", signStatusEl), h("p", { class: "notice err", role: "alert", text: "Could not read the state of the sign-in: " + err.message })); });
    }
    if (S.add.gcpSignin && S.add.gcpSignin.state) {
      showSignin(S.add.gcpSignin);
      if (S.add.gcpSignin.state === "running") { signin.disabled = true; startPoll(); }
    }
    signin.addEventListener("click", function () {
      signin.disabled = true;
      api("POST", "/api/gcp/login", {}).then(function (st) {
        showSignin(st);
        if (st && st.state === "running") startPoll();
        else signin.disabled = false;
      }, function (err) { signin.disabled = false; replace($("gcp-signin-status") || signStatusEl, h("p", { class: "notice err", role: "alert", text: "Could not start the sign-in: " + err.message })); });
    });
    check.addEventListener("click", function () {
      var req = gcpRequest(values(false));
      if (req.problem) { gate.failed(); replace(result, h("p", { class: "notice err", role: "alert", text: req.problem })); return; }
      check.disabled = true;
      replace(result, h("p", { class: "muted", role: "status", text: "Checking access…" }));
      var sent = JSON.stringify(req.body);
      api("POST", "/api/accounts/check", req.body).then(function (id) {
        check.disabled = false;
        if (JSON.stringify(gcpRequest(values(false)).body) !== sent) { gate.failed(); return; }
        replace(result, identityBox(id, null, "Project"));
        if (!name.value && id && id.cloud_id) name.value = id.cloud_id;
        gate.passed();
      }, function (err) {
        check.disabled = false;
        gate.failed();
        replace(result, h("p", { class: "notice err", role: "alert" }, linkText("Could not read project " + req.body.gcp_project + ": " + err.message)));
      });
    });
    var form = h("form", { class: "stack", novalidate: true, on: { submit: function (e) {
      e.preventDefault();
      if (gate.needCheck()) return;
      var req = gcpRequest(values(true));
      if (req.problem) { replace(addResult, h("p", { class: "notice err", role: "alert", text: req.problem })); return; }
      addAccount(req.body, addResult, add);
    } } });
    gate = checkGate(form, check);
    var perms = h("details", { class: "card fold", id: "gcp-perms" }, h("summary", { text: "Permissions CostMap needs" }),
      h("div", { class: "stack" },
        h("p", { class: "hint", text: GCP_ROLES }),
        h("p", null, h("a", { href: GCP_PERMS_URL, id: "gcp-perms-link", target: "_blank", rel: "noopener noreferrer", text: "docs/gcp-permissions.json on GitHub" })),
        codeBlock("gcp-role-cmd", "Create the custom role from that file", "gcloud iam roles create costmapReadOnly --project=PROJECT_ID --file=gcp-permissions.json", "Copy"),
        STATIC ? null : gcpPermsBlock()));
    if (STATIC) {
      return [h("ol", { class: "steps-list" },
        step(1, "Sign in with the Google Cloud CLI", h("p", { class: "hint", text: "Install the Google Cloud CLI (gcloud), then run:" }),
          codeBlock("gcp-cmd", "Command", GCP_ADC_CMD, "Copy", "gcp-copy"),
          h("p", { class: "hint", text: "Or use a service-account key file instead." })),
        step(2, "Enter the project id and check access", h("div", { class: "btnrow" }, earlyAccess("btn small"))),
        step(3, "Add and scan", h("div", { class: "btnrow" }, earlyAccess("btn primary small")))), perms];
    }
    // The projects of the signed-in account, to pick from instead of typing an id. Asked when the page opens (an
    // earlier sign-in may exist) and again after "Sign in with Google".
    var pickWrap = h("div", { id: "gcp-pick", class: "stack" });
    function loadProjects(afterSignin) {
      replace(pickWrap, h("p", { class: "muted", role: "status", text: "Looking for your projects…" }));
      api("GET", "/api/gcp/projects").then(function (d) {
        var list = (d && d.projects) || [];
        if (!list.length) { replace(pickWrap, h("p", { class: "hint", text: "This Google account sees no project. Type the project id below." })); return; }
        var sel = select("Project", [["", "Choose a project"]].concat(list.map(function (p) { return [p.id, p.name && p.name !== p.id ? p.name + " (" + p.id + ")" : p.id]; })), project.value.trim(), function (v) {
          project.value = v; reset(); name.value = "";
          if (v) check.click();
        }, { id: "gcp-project-pick" });
        replace(pickWrap, h("label", { class: "field" }, h("span", { text: "Your projects (" + list.length + ")" }), sel));
        if (list.length === 1 && !project.value.trim()) { sel.value = list[0].id; project.value = list[0].id; check.click(); }
        else if (afterSignin && project.value.trim()) check.click();
      }, function (err) {
        if (afterSignin && project.value.trim()) check.click();
        replace(pickWrap, afterSignin
          ? h("p", { class: "notice err", role: "alert", text: err.message })
          : h("p", { class: "hint", text: "Sign in first (step 1): then your projects are listed here." }));
      });
    }
    loadProjects(false);
    var others = h("details", { class: "fold-inline", id: "gcp-other-ways" }, h("summary", { text: "Other ways to sign in" }),
      h("div", { class: "stack" },
        h("p", { class: "hint", text: "Run this once in a terminal, then reload this page:" }),
        codeBlock("gcp-cmd", "Command", GCP_ADC_CMD, "Copy", "gcp-copy"),
        h("label", { class: "field" }, h("span", { text: "Or the path of a service-account key file" }), key),
        h("p", { class: "hint", text: "CostMap keeps the path only and reads the file at every scan." })));
    var advanced = h("details", { class: "fold-inline", id: "gcp-advanced" }, h("summary", { text: "Advanced: billing/quota project" }),
      h("div", { class: "stack" },
        h("label", { class: "field" }, h("span", { text: "Billing/quota project, optional" }), quota),
        h("p", { class: "hint", text: "With your own Google account, API calls are counted against this project. Empty: the scanned project (or, if Google refuses that, the quota project of your gcloud sign-in)." })));
    return [h("ol", { class: "steps-list" },
      step(1, "Sign in with Google", split(
        [h("div", { class: "btnrow" }, signin), signStatusEl, others],
        [h("p", { class: "hint", text: "A browser window opens: sign in with your Google account there and come back. CostMap runs the Google Cloud CLI (gcloud) for this and then only reads." }), others])),
      step(2, "Pick the project", split(
        [pickWrap, h("label", { class: "field" }, h("span", { text: "Or type the project id" }), project), h("div", { class: "btnrow" }, check), result, advanced],
        [h("p", { class: "hint", text: "The list shows the projects your Google account can see. CostMap checks access as soon as you pick one." }), advanced])),
      step(3, "Add and scan", split(
        append(form, h("label", { class: "field" }, h("span", { text: "Name in CostMap" }), name),
          h("div", { class: "btnrow" }, add, h("span", { class: "hint", text: "Checks access if needed, adds the project and starts the first scan." })), addResult),
        h("p", { class: "hint", text: "You can rename it later. The first scan takes a minute or two." })))), perms];
  }

  // existingProfileCard is the first and simplest way: a profile whose role or user already has the policy.
  function existingProfileCard() {
    var profiles = (S.state && S.state.aws_profiles) || [];
    var head = h("div", { class: "card-head" }, h("h2", { text: "Use an existing read-only profile" }));
    var card = h("section", { class: "card stack", id: "aws-existing" }, head,
      h("p", { class: "hint", text: "A profile in ~/.aws/config whose role or user has the CostMap policy." }));
    if (STATIC) return append(card, h("div", { class: "btnrow" }, earlyAccess("btn small")));
    var result = h("div"), addResult = h("div");
    var other = h("input", { class: "input", type: "text", id: "aws-other", name: "aws-profile-name", autocomplete: "off", spellcheck: "false", "aria-label": "AWS profile name" });
    var otherWrap = h("div", { hidden: profiles.length > 0 }, other, h("p", { class: "hint", text: "Profiles that exist only in the credentials file are not listed." }));
    var options = [["", "Choose a profile"]].concat(profiles.map(function (p) { return [p, p]; })).concat([["]other", "Another profile…"]]);
    var name = h("input", { class: "input", type: "text", id: "aws-name", name: "aws-account-name", autocomplete: "off", maxlength: "60", placeholder: "for example prod-aws" });
    var add = h("button", { type: "submit", id: "aws-add", class: "btn primary", text: "Add and scan", disabled: true });
    var check = h("button", { type: "button", id: "aws-check", class: "btn", text: "Check access" });
    var sel = select("AWS profile", options, profiles.length ? "" : "]other", function (v) { otherWrap.hidden = v !== "]other"; reset(); }, { id: "aws-profile", name: "aws-profile" });
    function profile() { return sel.value === "]other" ? other.value.trim() : sel.value; }
    function reset() { add.disabled = true; clear(result); }
    other.addEventListener("input", reset);
    check.addEventListener("click", function () {
      var p = profile();
      if (!p) { replace(result, h("p", { class: "notice err", role: "alert", text: "Choose a profile first." })); return; }
      check.disabled = true;
      replace(result, h("p", { class: "muted", role: "status", text: "Checking access…" }));
      api("POST", "/api/accounts/check", { provider: "aws", aws_profile: p }).then(function (id) {
        check.disabled = false;
        if (profile() !== p) return;
        replace(result, identityBox(id));
        add.disabled = atLimit();
        if (!name.value) name.value = p;
      }, function (err) {
        check.disabled = false;
        replace(result, h("p", { class: "notice err", role: "alert", text: "Could not sign in with profile " + p + ": " + err.message }));
      });
    });
    var form = h("form", { class: "stack", novalidate: true, on: { submit: function (e) {
      e.preventDefault();
      addAccount({ provider: "aws", name: name.value.trim() || profile(), aws_profile: profile() }, addResult, add);
    } } });
    return append(card, h("label", { class: "field" }, h("span", { text: "Profile" }), sel), otherWrap, h("div", { class: "btnrow" }, check), result,
      append(form, h("label", { class: "field" }, h("span", { text: "Name in CostMap" }), name),
        h("div", { class: "btnrow" }, add, h("span", { class: "hint", text: "The first scan starts right away." })), addResult));
  }

  // manualSetup is the written way, folded: the policy to attach and the lines of a profile.
  function manualSetup() {
    return h("details", { class: "card fold", id: "aws-profile-by-hand" }, h("summary", { text: "Write the profile yourself" }),
      h("div", { class: "stack" },
        h("h3", { text: "1. Attach this read-only policy to a role or user" }),
        policyBlock(),
        h("p", { class: "hint", text: "Read-only: only List, Describe and Get calls, no paid APIs such as Cost Explorer, no stored AWS keys." }),
        h("p", { class: "hint", text: "The AWS managed policy ReadOnlyAccess also works, but it is broader: it also allows reading the data in S3 buckets and DynamoDB tables." }),
        h("h3", { text: "2. Add a profile to ~/.aws/config" }),
        codeBlock("aws-config-role", "With a role", AWS_ROLE_EXAMPLE, "Copy"),
        codeBlock("aws-config-sso", "With single sign-on (then: aws sso login --profile costmap)", AWS_SSO_EXAMPLE, "Copy"),
        h("p", { class: "hint", text: "Access keys: aws configure --profile costmap. CostMap never opens ~/.aws/credentials itself." }),
        h("h3", { text: "3. Pick it under “Use an existing read-only profile”" })));
  }

  // The setup of an AWS account from the page: the state lives in S.add.setup, so that a new rendering of the page
  // (a change of the state, a scan event) keeps it; setupBox is redrawn in place while the stack is polled.
  function setupState() {
    if (!S.add.setup) S.add.setup = { base: "", start: null, err: "", busy: false, stack: null, stackErr: "", polling: false, since: 0, seq: 0, done: "", work: "", workErr: "", name: "" };
    return S.add.setup;
  }

  function resetSetup() {
    var st = setupState();
    st.seq++;
    st.start = null; st.err = ""; st.stack = null; st.stackErr = ""; st.polling = false; st.done = ""; st.work = ""; st.workErr = ""; st.name = "";
  }

  function redrawSetup() {
    var box = $("aws-setup");
    if (box && S.route.page === "add" && S.route.provider === "aws") box.parentNode.replaceChild(setupSteps(), box);
  }

  function setupStartCall(base) {
    var st = setupState();
    resetSetup();
    st.base = base; st.busy = true;
    var seq = st.seq;
    redrawSetup();
    api("POST", "/api/aws/setup/start", { base_profile: base }).then(function (d) {
      if (seq !== st.seq) return;
      st.start = d || null;
      st.name = d && d.account_id ? "AWS " + d.account_id : "";
    }, function (err) { if (seq === st.seq) st.err = err.message; }).then(function () {
      if (seq !== st.seq) return;
      st.busy = false;
      redrawSetup();
    });
  }

  // pollStack asks for the stack every SETUP_POLL_MS until it is complete or failed, the page is left, or
  // SETUP_POLL_MAX_MS have passed.
  function pollStack() {
    var st = setupState();
    if (!st.start || st.polling) return;
    st.polling = true; st.since = Date.now();
    var seq = st.seq;
    var tick = function () {
      if (seq !== st.seq || !st.polling) return;
      if (S.route.page !== "add" || S.route.provider !== "aws" || Date.now() - st.since > SETUP_POLL_MAX_MS) { st.polling = false; redrawSetup(); return; }
      api("POST", "/api/aws/setup/stack", { base_profile: st.start.base_profile, region: st.start.region }).then(function (d) {
        if (seq !== st.seq) return;
        st.stack = d || null; st.stackErr = "";
      }, function (err) { if (seq === st.seq) st.stackErr = err.message; }).then(function () {
        if (seq !== st.seq) return;
        var state = st.stack && st.stack.state;
        if (state === "complete" || state === "failed") st.polling = false;
        redrawSetup();
        if (st.polling) setTimeout(tick, SETUP_POLL_MS);
      });
    };
    redrawSetup();
    tick();
  }

  // finishSetup appends the profile, checks access through it, adds the account and starts its first scan: the
  // normal way of adding an account, so that the plan's limits apply as for any other.
  function finishSetup() {
    var st = setupState();
    var seq = st.seq;
    var s = st.start, nameEl = $("setup-name");
    if (nameEl) st.name = nameEl.value.trim();
    var name = st.name || "AWS " + s.account_id;
    var say = function (t) { if (seq === st.seq) { st.work = t; st.workErr = ""; redrawSetup(); } };
    var stop = function (err) { if (seq === st.seq) { st.work = ""; st.workErr = err.message; redrawSetup(); } };
    say("Adding the lines to " + (st.stack.profile.file || "~/.aws/config") + "…");
    api("POST", "/api/aws/setup/profile", { base_profile: s.base_profile, region: s.region }).then(function (w) {
      st.written = w;
      say("Checking access through profile " + w.profile + "…");
      return api("POST", "/api/aws/setup/verify", { profile: w.profile });
    }).then(function (v) {
      say("Access works (account " + v.account_id + "). Adding the account…");
      return api("POST", "/api/accounts", { provider: "aws", name: name, aws_profile: v.profile });
    }).then(function (res) {
      var acct = (res && res.account) || {};
      if (seq !== st.seq) return;
      st.done = acct.name || name; st.work = "";
      redrawSetup();
      return loadState().then(function () { loadTree(); return acct.id ? startScan([acct.id]) : null; });
    }).catch(function (err) {
      if (err.code === "license_required" && !err.message) err = new Error(limitLine() + limitAction());
      stop(err);
    });
  }

  function setupSteps() {
    var st = setupState();
    var profiles = (S.state && S.state.aws_profiles) || [];
    var s = st.start, stack = st.stack;
    var phase = setupPhase(st);

    // Step 1: the profile the user normally uses.
    var one = [h("p", { class: "hint", text: "One that may create IAM roles. CostMap asks AWS who it is; nothing is created yet." })];
    if (STATIC) one.push(h("div", { class: "btnrow" }, earlyAccess("btn small")));
    else {
      var sel = select("Profile you normally use", [["", "Choose a profile"]].concat(profiles.map(function (p) { return [p, p]; })), st.base, function (v) { st.base = v; }, { id: "setup-base", name: "setup-base" });
      var go1 = h("button", { type: "button", class: "btn", id: "setup-start", text: st.busy ? "Asking AWS…" : "Continue", disabled: st.busy });
      go1.addEventListener("click", function () {
        if (!sel.value) { st.err = "Choose a profile first."; redrawSetup(); return; }
        setupStartCall(sel.value);
      });
      one.push(h("label", { class: "field" }, h("span", { text: "Profile" }), sel), h("div", { class: "btnrow" }, go1));
      if (!profiles.length) one.push(h("p", { class: "hint", text: "No profile found in ~/.aws/config. Sign in with the AWS CLI first (aws configure sso or aws configure)." }));
      if (st.err) one.push(h("p", { class: "notice err", role: "alert", text: st.err }));
      if (s && s.stop) one.push(h("p", { class: "notice warn", id: "setup-stop", role: "alert", text: s.stop }));
      if (s && !s.stop) {
        var who = h("div", { class: "notice ok", role: "status" }, h("strong", { text: "Account " + s.account_id + ". " }), "Signed in as " + s.principal + ". The stack goes to " + s.region + ".");
        (s.notes || []).forEach(function (n) { append(who, h("div", { class: "hint", text: n })); });
        one.push(who);
      }
    }

    // Step 2: the stack, created by the user in AWS.
    var two = [h("p", { class: "hint", text: "AWS opens with the CostMap template filled in: one IAM role that can only read, and that only your profile may use. Tick the acknowledgement at the bottom and click Create stack." })];
    if (STATIC) two.push(h("div", { class: "btnrow" }, earlyAccess("btn primary small")));
    else if (s && !s.stop) {
      var open = h("a", { class: "btn primary", id: "setup-open", href: s.console_url, target: "_blank", rel: "noopener noreferrer", text: "Create read-only access in AWS" });
      open.addEventListener("click", function () { pollStack(); });
      two.push(h("div", { class: "btnrow" }, open, h("a", { href: s.template_url, target: "_blank", rel: "noopener noreferrer", class: "hint", text: "View the template (v" + s.template_version + ")" })));
      var line = stackLine(stack, st.polling);
      if (line) {
        var status = h("div", { class: "notice " + line.cls, id: "setup-status", role: line.cls === "err" ? "alert" : "status" }, line.text);
        if (stack && stack.events && stack.events.length && stack.state !== "complete") {
          append(status, h("ul", { class: "events" }, stack.events.slice(0, 5).map(function (e) {
            return h("li", null, h("span", { class: "mono", text: e.status }), " " + e.resource + (e.reason ? ": " + e.reason : ""));
          })));
        }
        two.push(status);
      }
      if (st.stackErr) two.push(h("p", { class: "notice err", role: "alert", text: "Could not read the stack: " + st.stackErr }));
      if (!st.polling && phase === "create") {
        var again = h("button", { type: "button", class: "btn small", id: "setup-poll", text: stack ? "Check again" : "I created it already" });
        again.addEventListener("click", function () { pollStack(); });
        two.push(h("div", { class: "btnrow" }, again));
      }
    }

    // Step 3: the profile CostMap appends, shown before it is written.
    var three = [];
    var prof = stack && stack.profile;
    if (STATIC) {
      three.push(codeBlock("setup-lines", "Lines CostMap adds to ~/.aws/config", profilePreview("123456789012", "admin", "eu-central-1", "arn:aws:iam::123456789012:role/CostMapReadOnly-CostMapReadOnly-EXAMPLE"), "Copy"),
        h("p", { class: "hint", text: "With a backup of the file first. Then CostMap checks access, adds the account and starts the first scan." }),
        h("div", { class: "btnrow" }, earlyAccess("btn primary small")));
    } else if (prof) {
      three.push(codeBlock("setup-lines", "Lines CostMap adds to " + prof.file, prof.lines, "Copy"));
      if (prof.existing === "differs") {
        three.push(h("p", { class: "notice warn", role: "alert", text: prof.file + " already has a profile " + prof.name + " with other settings. CostMap leaves it as it is: remove it there, or pick it under “Use an existing read-only profile”." }));
      } else if (st.done) {
        three.push(h("p", { class: "notice ok", role: "status", id: "setup-done", text: "Connected " + st.done + ". The first scan has started." }));
      } else {
        var nm = h("input", { class: "input", type: "text", id: "setup-name", name: "setup-account-name", autocomplete: "off", maxlength: "60", value: st.name });
        var write = h("button", { type: "button", class: "btn primary", id: "setup-write", text: prof.existing === "present" ? "Use this profile and scan" : "Add these lines and scan", disabled: !!st.work || atLimit() });
        write.addEventListener("click", finishSetup);
        three.push(h("p", { class: "hint", text: prof.existing === "present" ? "These lines are already in " + prof.file + "." : "CostMap keeps a backup of " + prof.file + " and changes no other line." }),
          h("label", { class: "field" }, h("span", { text: "Name in CostMap" }), nm), h("div", { class: "btnrow" }, write));
        if (st.work) three.push(h("p", { class: "muted", role: "status", text: st.work }));
        if (st.workErr) three.push(h("p", { class: "notice err", role: "alert", text: st.workErr }));
      }
    } else {
      three.push(h("p", { class: "hint", text: "When the stack is complete, CostMap shows the lines it adds to ~/.aws/config and adds them when you click." }));
    }

    return h("ol", { class: "steps-list", id: "aws-setup" },
      step(1, "Pick the profile you normally use", one),
      step(2, "Create the role in AWS", two),
      step(3, "Add the profile and scan", three));
  }

  // ---- Two ways to connect an account ----
  // Manual: the user creates a read-only key in the cloud's own console and pastes it here; CostMap keeps the
  // secret in the OS keychain. Written for people without a technical background, and the only way in a browser.
  // Automatic: CostMap uses this computer's AWS CLI or gcloud. Only inside the Mac app (state.app), where it is
  // offered next to the manual way.
  var AWS_IAM_CREATE_URL = "https://console.aws.amazon.com/iam/home#/users/create";
  var AWS_IAM_USERS_URL = "https://console.aws.amazon.com/iam/home#/users";
  var GCP_SA_URL = "https://console.cloud.google.com/iam-admin/serviceaccounts";
  var AWS_KEY_ID_RE = /^AKIA[A-Z0-9]{16}$/;

  function inApp() { return !!(S.state && S.state.app === true); }

  // modeFlow shows the manual way, and in the Mac app a choice between it and the automatic way.
  function modeOf(provider, autoDefault) {
    if (STATIC || !inApp()) return "manual";
    return (S.add.mode && S.add.mode[provider]) || (autoDefault ? "auto" : "manual");
  }

  function modeFlow(provider, manual, auto, autoLabel, autoHint, autoDefault) {
    if (STATIC || !inApp()) {
      return [manual(), h("p", { class: "hint", id: provider + "-auto-note", text: autoHint + " The CostMap Mac app can use them for you (choose Automatic there)." })];
    }
    if (!S.add.mode) S.add.mode = {};
    var mode = S.add.mode[provider] || (autoDefault ? "auto" : "manual");
    var texts = { manual: "Create a read-only key in your browser and paste it here. No other tools needed.", auto: autoLabel };
    var tab = function (m, title) {
      var b = h("button", { type: "button", role: "tab", id: provider + "-mode-" + m, "aria-selected": String(mode === m), "aria-controls": provider + "-mode-panel", tabindex: mode === m ? "0" : "-1", text: title });
      b.addEventListener("click", function () { S.add.mode[provider] = m; renderPage(); });
      return b;
    };
    var bar = h("div", { class: "tabs mode-tabs", role: "tablist", "aria-label": "How to connect" }, tab("manual", "Manual"), tab("auto", "Automatic"));
    var panel = h("div", { role: "tabpanel", id: provider + "-mode-panel", "aria-labelledby": provider + "-mode-" + mode, class: "stack" },
      h("p", { class: "hint mode-text", text: texts[mode] }), mode === "auto" ? auto() : manual());
    return [bar, panel];
  }

  // split is what one step box holds: what to do. How to do it is explained in the guide beside the steps
  // (guideFor), so the box stays short; the second argument is kept for the reader of the code only.
  function split(todo) {
    return h("div", { class: "step-do" }, todo);
  }

  // ---- The guide beside the steps: plain text, a section per step, (i) links to the cloud's own documentation.
  var DOCS = {
    awsUser: "https://docs.aws.amazon.com/IAM/latest/UserGuide/id_users_create.html",
    awsKeys: "https://docs.aws.amazon.com/IAM/latest/UserGuide/id_credentials_access-keys.html",
    awsReadOnly: "https://docs.aws.amazon.com/aws-managed-policy/latest/reference/ReadOnlyAccess.html",
    awsCLI: "https://docs.aws.amazon.com/cli/latest/userguide/cli-configure-files.html",
    gcpSA: "https://cloud.google.com/iam/docs/service-accounts-create",
    gcpKeys: "https://cloud.google.com/iam/docs/keys-create-delete",
    gcpRoles: "https://cloud.google.com/iam/docs/roles-overview",
    gcpOrgPolicy: "https://cloud.google.com/resource-manager/docs/organization-policy/restricting-service-accounts",
    gcpADC: "https://cloud.google.com/docs/authentication/provide-credentials-adc",
    upcloudAPI: "https://upcloud.com/docs/guides/getting-started-upcloud-api/"
  };
  function info(text, url) {
    return h("p", { class: "info-line" }, h("a", { class: "info-link", href: url, target: "_blank", rel: "noopener noreferrer" },
      h("span", { class: "info-i", "aria-hidden": "true", text: "i" }), text));
  }
  function gsec(n, title) {
    var sec = h("section", { class: "guide-sec" }, h("h3", null, n ? h("span", { class: "guide-no", text: n + "." }) : null, title));
    for (var i = 2; i < arguments.length; i++) appendOne(sec, typeof arguments[i] === "string" ? h("p", { text: arguments[i] }) : arguments[i]);
    return sec;
  }

  function guideFor(provider, mode) {
    if (provider === "aws" && mode === "manual") return [
      gsec(0, "What you are doing", "CostMap needs to read what runs in your AWS account. You give it a key that can only look: it cannot start, change or delete anything. The key stays on this computer.",
        "You need an AWS login that may create users (an administrator, or someone with IAM rights). If you do not have one, ask your AWS admin to do steps 1 and 2 and to send you the two values in a safe way."),
      gsec(1, "Create a read-only user", "An IAM user is a separate identity inside your AWS account, used only by CostMap. Calling it costmap-readonly makes it easy to recognise and remove later. It needs no password and no access to the AWS console.",
        howList(["On the page that opens, enter the user name costmap-readonly.", "Leave “Provide user access to the AWS Management Console” unticked and click Next.",
          "Choose “Attach policies directly”.",
          "The search finds about 200 policies with ReadOnlyAccess in their name. To find the right one, set “Filter by Type” to “AWS managed - job function”, then type ReadOnlyAccess in the search box.",
          "Tick the policy named exactly ReadOnlyAccess (its description: “Provides read-only access to AWS services and resources”). Not AmazonS3ReadOnlyAccess or any other.",
          "Click Next, check the summary and click Create user."]),
        "ReadOnlyAccess is a policy made by AWS. It allows listing and describing everything, and nothing that changes your account. It also allows reading the files in S3 buckets and the items in DynamoDB tables: CostMap never reads them, it only counts and sizes them.",
        info("AWS: creating an IAM user", DOCS.awsUser), info("AWS: the ReadOnlyAccess policy", DOCS.awsReadOnly),
        h("details", { class: "fold-inline", id: "aws-policy-fold" }, h("summary", { text: "Tighter access: the CostMap policy" }),
          h("div", { class: "stack" }, h("p", { text: "This policy allows exactly the calls CostMap makes and no others. In AWS: IAM, Policies, Create policy, JSON; paste it, save it as CostMapReadOnly and attach it in step 1 instead of ReadOnlyAccess." }),
            STATIC ? null : policyBlock()))),
      gsec(2, "Create an access key", "An access key is how a program signs in as the user: two values, the access key ID (20 characters, starting with AKIA) and the secret access key (40 characters).",
        howList(["Open the list of users and click costmap-readonly.", "Open the tab Security credentials and scroll to Access keys.", "Click Create access key. AWS asks what the key is for: choose “Third-party service”, tick the confirmation and click Next.",
          "Click Create access key. Leave the page open: the secret access key is shown only once."]),
        "AWS may suggest other ways than an access key. For a key that can only read, used on your own computer, an access key is fine. If you lose the secret, delete the key and create a new one.",
        info("AWS: managing access keys", DOCS.awsKeys)),
      gsec(3, "Paste the key", "Copy the two values into the fields on the left. “Check access” asks AWS who the key belongs to (one call, sts:GetCallerIdentity) and shows the account number. “Add and scan” then adds the account and starts the first scan, which takes one to a few minutes.",
        "The secret access key is kept in the keychain of this computer, never in a file and never shown again. To stop CostMap's access at any time: in AWS open the user costmap-readonly, Security credentials, and deactivate or delete the key; or delete the user.")];
    if (provider === "aws") return [
      gsec(0, "What you are doing", "Automatic uses the AWS CLI on this Mac. CostMap never reads your AWS keys itself; the AWS SDK signs in with a profile, as the aws command does."),
      gsec(1, "A profile you already have", "If a profile in ~/.aws/config already has read-only rights, pick it and check access. That is all."),
      gsec(2, "Or create read-only access in one click", "Pick the profile you normally use (one that may create IAM roles). CostMap opens CloudFormation with a template that creates one role with the CostMap read-only policy, which only your profile may use. You click Create stack in AWS; CostMap then adds a profile for that role to ~/.aws/config (with a backup of the file) and starts the scan."),
      info("AWS: profiles in the config file", DOCS.awsCLI)];
    if (provider === "gcp" && mode === "manual") return [
      gsec(0, "What you are doing", "CostMap needs to read what runs in one Google Cloud project. You give it the key of a service account that may only look. The key stays on this computer.",
        "You need rights to create service accounts in the project (Owner, or the role Service Account Admin). If you do not have them, ask your Google Cloud admin to do steps 2 and 3 and send you the key file in a safe way."),
      gsec(1, "Find the project id", "The project id is the unique name of the project, in lowercase letters, digits and hyphens. In the Google Cloud console it is shown in the project picker at the top and on the Dashboard. The display name can differ from the id: CostMap needs the id. Choosing the key file in step 4 fills it in for you."),
      gsec(2, "Create a read-only service account", "A service account is an identity for a program, not a person. Calling it costmap-readonly makes it easy to recognise and remove later.",
        howList(["On the page that opens, click Create service account.", "Name: costmap-readonly. Click Create and continue.", "Under “Grant this service account access”, choose the role Viewer (under Basic). Click Continue, then Done."]),
        "Viewer may read the settings of everything in the project, and change nothing. CostMap also offers a narrower custom role (in the Automatic tab of the Mac app, under permissions).",
        info("Google Cloud: create service accounts", DOCS.gcpSA), info("Google Cloud: basic roles such as Viewer", DOCS.gcpRoles)),
      gsec(3, "Download its key", howList(["In the list, click the service account costmap-readonly.", "Open the tab Keys, click Add key, then Create new key.", "Choose JSON and click Create. A file downloads, usually into your Downloads folder."]),
        "Many organisations forbid service-account keys (the policy “Disable service account key creation”, on by default for new organisations). Google then says so when you click Create. Ask your admin for an exception for this project, or use the Automatic way in the CostMap Mac app.",
        info("Google Cloud: create and delete keys", DOCS.gcpKeys), info("Google Cloud: the policy that blocks keys", DOCS.gcpOrgPolicy)),
      gsec(4, "Choose the file", "Choose the downloaded file in the field on the left. “Check access” reads the project once; “Add and scan” adds it and starts the first scan.",
        "The key is kept in the keychain of this computer, never in a file. You can delete the downloaded file afterwards. To stop CostMap's access: in Google Cloud open the service account, Keys, and delete the key; or delete the service account.")];
    if (provider === "gcp") return [
      gsec(0, "What you are doing", "Automatic signs you in with your own Google account through the Google Cloud CLI (gcloud) on this Mac. CostMap then reads with your rights, sending only read (GET) requests, and lists the projects you can see."),
      gsec(1, "Sign in", "“Sign in with Google” opens a browser window. Choose your account and allow access; the window then says you can close it. gcloud stores the sign-in on this computer as Application Default Credentials. Without gcloud installed, the page links to its installer.",
        info("Google Cloud: Application Default Credentials", DOCS.gcpADC)),
      gsec(2, "Pick the project", "The list shows every active project your account can see. Picking one checks access at once. Google counts the requests against a “quota project”: by default the scanned project itself, so its APIs only need to be on there. Change it under Advanced only if Google asks you to."),
      gsec(3, "Add and scan", "Adds the project and starts the first scan. The sign-in stays valid until you sign out with gcloud or Google ends the session.")];
    if (provider === "upcloud") return [
      gsec(0, "What you are doing", "CostMap needs an UpCloud API token to read your servers, storage and other resources. It sends only read requests."),
      gsec(1, "Create an API token", "In the UpCloud Control Panel open Account, API tokens (in a workspace: Workspace settings, API tokens) and create a token. UpCloud tokens cannot be limited to reading, so give the token an expiry date and an allowed IP range: your own address.",
        info("UpCloud: getting started with the API", DOCS.upcloudAPI)),
      gsec(2, "Paste it", "“Check access” reads your account once. The token is kept in the keychain of this computer and never shown again. Delete the token in UpCloud to stop CostMap's access.")];
    return [];
  }

  // helpBox offers a person who is stuck: a free video call, or an email that already names the provider, the
  // step and the last error shown on the page (no key: the fields with secrets are never read).
  var HELP_EMAIL = "hello@moveinfra.eu";
  function helpBox(provider) {
    var mail = h("a", { class: "btn", id: "help-email", href: "mailto:" + HELP_EMAIL, text: "Email us what went wrong" });
    mail.addEventListener("click", function () {
      var errs = document.querySelectorAll("#main .notice.err");
      var last = errs.length ? errs[errs.length - 1].textContent : "";
      var body = "Hello,\n\nI am connecting " + providerLabel(provider) + " in CostMap " + ((S.state && S.state.version) || "") +
        ".\nWhere I am stuck (which step):\n\n" + (last ? "The message CostMap shows:\n" + last.slice(0, 600) + "\n" : "") +
        "\n(Please do not send keys or tokens.)\n";
      mail.href = "mailto:" + HELP_EMAIL + "?subject=" + encodeURIComponent("CostMap: help connecting " + providerLabel(provider)) + "&body=" + encodeURIComponent(body);
    });
    return h("aside", { class: "card help-box", id: "help-box" },
      h("h2", { text: "Stuck? We help you connect it" }),
      h("p", { class: "hint", text: "Tell us where it stops, and we fix it together on a free video call. You keep the keys: we never ask for them." }),
      h("div", { class: "btnrow" },
        h("a", { class: "btn primary", id: "help-call", href: CALL_URL, target: "_blank", rel: "noopener noreferrer", text: "Book a free call" }), mail));
  }

  function howList(items) {
    return h("ol", { class: "how" }, items.map(function (t) { return h("li", null, t); }));
  }

  function keychainNote() {
    var place = secretPlace(STATIC ? "keyring" : S.state && S.state.secret_backend);
    return h("p", { class: "hint", text: "Kept in " + place + ", never in a file and never shown again. CostMap only reads: it cannot change or delete anything." });
  }

  // awsManualFlow: an IAM user with read-only access and its access key, pasted into the page.
  function awsManualFlow() {
    var result = h("div"), addResult = h("div");
    var keyID = h("input", { class: "input mono", type: "text", id: "aws-key-id", name: "aws-access-key-id", autocomplete: "off", spellcheck: "false", maxlength: "20", placeholder: "AKIA…" });
    var secret = h("input", { class: "input", type: "password", id: "aws-secret", name: "aws-secret-access-key", autocomplete: "off", spellcheck: "false", maxlength: "128" });
    var name = h("input", { class: "input", type: "text", id: "aws-key-name", name: "aws-account-name", autocomplete: "off", maxlength: "60", placeholder: "for example prod-aws" });
    var add = h("button", { type: "submit", id: "aws-key-add", class: "btn primary", text: "Add and scan", disabled: atLimit() });
    var check = h("button", { type: "button", id: "aws-key-check", class: "btn", text: "Check access" });
    function body() { return { provider: "aws", aws_access_key_id: keyID.value.trim(), token: secret.value.trim(), name: name.value.trim() }; }
    function problem(b) {
      if (/^ASIA/.test(b.aws_access_key_id)) return "This is a temporary key (it starts with ASIA). Create an access key for the IAM user instead: it starts with AKIA.";
      if (!AWS_KEY_ID_RE.test(b.aws_access_key_id)) return "Paste the access key ID: 20 characters, starting with AKIA.";
      if (b.token.length < 30) return "Paste the secret access key too (40 characters).";
      return "";
    }
    var gate;
    [keyID, secret].forEach(function (el) { el.addEventListener("input", function () { gate.reset(); clear(result); }); });
    check.addEventListener("click", function () {
      var b = body(), p = problem(b);
      if (p) { gate.failed(); replace(result, h("p", { class: "notice err", role: "alert", text: p })); return; }
      check.disabled = true;
      replace(result, h("p", { class: "muted", role: "status", text: "Checking access…" }));
      api("POST", "/api/accounts/check", { provider: "aws", aws_access_key_id: b.aws_access_key_id, token: b.token }).then(function (id) {
        check.disabled = false;
        replace(result, identityBox(id));
        if (!name.value && id && id.cloud_id) name.value = "AWS " + id.cloud_id;
        gate.passed();
      }, function (err) {
        check.disabled = false;
        gate.failed();
        replace(result, h("p", { class: "notice err", role: "alert", text: "AWS did not accept this key: " + err.message }));
      });
    });
    var form = h("form", { class: "stack", novalidate: true, on: { submit: function (e) {
      e.preventDefault();
      if (gate.needCheck()) return;
      var b = body(), p = problem(b);
      if (p) { replace(addResult, h("p", { class: "notice err", role: "alert", text: p })); return; }
      if (!b.name) b.name = "AWS " + b.aws_access_key_id.slice(-4);
      addAccount(b, addResult, add).then(function (acct) { if (acct) secret.value = ""; });
    } } });
    gate = checkGate(form, check);
    var openCreate = STATIC ? earlyAccess("btn small")
      : h("a", { class: "btn", id: "aws-open-iam", href: AWS_IAM_CREATE_URL, target: "_blank", rel: "noopener noreferrer", text: "Open AWS: create a user" });
    var openUsers = STATIC ? null
      : h("a", { class: "btn", id: "aws-open-users", href: AWS_IAM_USERS_URL, target: "_blank", rel: "noopener noreferrer", text: "Open AWS: users" });
    return h("ol", { class: "steps-list", id: "aws-manual" },
      step(1, "Create a read-only user in AWS", split(
        [h("p", { text: "Open the AWS console (sign in as usual) on the page for a new user." }), h("div", { class: "btnrow" }, openCreate)],
        [howList(["User name: costmap-readonly. Leave “Provide user access to the AWS Management Console” unticked. Click Next.",
          "Choose “Attach policies directly”, set “Filter by Type” to “AWS managed - job function” and tick ReadOnlyAccess. Click Next, then Create user."])])),
      step(2, "Create an access key", split(
        [h("p", { text: "Open the list of users and create a key for costmap-readonly." }), openUsers ? h("div", { class: "btnrow" }, openUsers) : null],
        howList(["Click the user costmap-readonly, then the tab Security credentials.",
          "Under Access keys click Create access key. Choose “Third-party service”, confirm and click Next, then Create access key.",
          "Keep that page open: the secret access key is shown only once."]))),
      step(3, "Paste the key and add the account", split(
        STATIC ? h("div", { class: "btnrow" }, earlyAccess("btn primary small"))
          : [h("label", { class: "field" }, h("span", { text: "Access key ID" }), keyID),
            h("label", { class: "field" }, h("span", { text: "Secret access key" }), secret),
            h("div", { class: "btnrow" }, check), result,
            append(form, h("label", { class: "field" }, h("span", { text: "Name in CostMap" }), name),
              h("div", { class: "btnrow" }, add, h("span", { class: "hint", text: "Checks access, adds the account and starts the first scan." })), addResult)],
        [h("p", { class: "hint", text: "Copy both values from the AWS page of step 2: the access key ID (starts with AKIA) and the secret access key." }),
          keychainNote(),
          h("p", { class: "hint", text: "To stop CostMap's access at any time, delete the access key in AWS." })])));
  }

  // gcpManualFlow: a service account with the Viewer role and its JSON key file, chosen in the page.
  function gcpManualFlow() {
    var result = h("div"), addResult = h("div");
    var keyText = "";
    var project = h("input", { class: "input", type: "text", id: "gcpm-project", name: "gcp-project", autocomplete: "off", spellcheck: "false", maxlength: "100", placeholder: "for example example-project-123456" });
    var file = h("input", { class: "file-input", type: "file", id: "gcpm-file", name: "gcp-key-file", accept: ".json,application/json" });
    var fileNote = h("p", { class: "hint", id: "gcpm-file-note", role: "status" });
    var name = h("input", { class: "input", type: "text", id: "gcpm-name", name: "gcp-account-name", autocomplete: "off", maxlength: "60", placeholder: "for example prod-gcp" });
    var add = h("button", { type: "submit", id: "gcpm-add", class: "btn primary", text: "Add and scan", disabled: atLimit() });
    var check = h("button", { type: "button", id: "gcpm-check", class: "btn", text: "Check access" });
    var openSA = STATIC ? earlyAccess("btn small")
      : h("a", { class: "btn", id: "gcpm-open", href: GCP_SA_URL, target: "_blank", rel: "noopener noreferrer", text: "Open Google Cloud: service accounts" });
    function link() { if (!STATIC) openSA.href = GCP_SA_URL + (project.value.trim() ? "?project=" + encodeURIComponent(project.value.trim()) : ""); }
    var gate;
    function reset() { gate.reset(); clear(result); }
    project.addEventListener("input", function () { link(); reset(); });
    file.addEventListener("change", function () {
      reset(); keyText = ""; fileNote.textContent = "";
      var f = file.files && file.files[0];
      if (!f) return;
      if (f.size > 16384) { fileNote.textContent = "This file is too large to be a key file."; return; }
      var r = new FileReader();
      r.onload = function () {
        var t = String(r.result || "");
        var j = null;
        try { j = JSON.parse(t); } catch (e) { j = null; }
        if (!j || j.type !== "service_account") { fileNote.textContent = "This is not a service-account key file. Download a JSON key (step 3)."; return; }
        keyText = t;
        fileNote.textContent = "Key of " + (j.client_email || "a service account") + ".";
        if (!project.value.trim() && j.project_id) { project.value = j.project_id; link(); }
      };
      r.readAsText(f);
    });
    function body() { return { provider: "gcp", gcp_project: project.value.trim(), gcp_key: keyText, name: name.value.trim() }; }
    function problem(b) {
      if (!b.gcp_project) return "Enter the project id first.";
      if (!b.gcp_key) return "Choose the key file you downloaded.";
      return "";
    }
    check.addEventListener("click", function () {
      var b = body(), p = problem(b);
      if (p) { gate.failed(); replace(result, h("p", { class: "notice err", role: "alert", text: p })); return; }
      check.disabled = true;
      replace(result, h("p", { class: "muted", role: "status", text: "Checking access…" }));
      api("POST", "/api/accounts/check", { provider: "gcp", gcp_project: b.gcp_project, gcp_key: b.gcp_key }).then(function (id) {
        check.disabled = false;
        replace(result, identityBox(id, null, "Project"));
        if (!name.value && id && id.cloud_id) name.value = id.cloud_id;
        gate.passed();
      }, function (err) {
        check.disabled = false;
        gate.failed();
        replace(result, h("p", { class: "notice err", role: "alert" }, linkText("Could not read project " + b.gcp_project + ": " + err.message)));
      });
    });
    var form = h("form", { class: "stack", novalidate: true, on: { submit: function (e) {
      e.preventDefault();
      if (gate.needCheck()) return;
      var b = body(), p = problem(b);
      if (p) { replace(addResult, h("p", { class: "notice err", role: "alert", text: p })); return; }
      if (!b.name) b.name = b.gcp_project;
      addAccount(b, addResult, add).then(function (acct) { if (acct) { keyText = ""; file.value = ""; } });
    } } });
    gate = checkGate(form, check);
    return h("ol", { class: "steps-list", id: "gcp-manual" },
      step(1, "Enter your project id", split(
        STATIC ? null : h("label", { class: "field" }, h("span", { text: "Project id" }), project),
        h("p", { class: "hint", text: "In the Google Cloud console, the project picker at the top shows it (for example my-shop-123456). Choosing the key file in step 4 fills it in too." }))),
      step(2, "Create a read-only service account", split(
        [h("p", { text: "Open the service accounts of the project." }), h("div", { class: "btnrow" }, openSA)],
        howList(["Click Create service account. Name: costmap-readonly. Click Create and continue.",
          "Role: Viewer (under Basic). Click Continue, then Done."]))),
      step(3, "Download its key", split(
        h("p", { text: "On the same page, download a JSON key of costmap-readonly." }),
        [howList(["Click the service account costmap-readonly, then the tab Keys.",
          "Click Add key, Create new key, choose JSON and click Create. A file downloads."]),
          h("p", { class: "hint", text: "If Google says key creation is disabled by an organization policy, ask your Google Cloud admin, or use the Automatic way in the CostMap Mac app." })])),
      step(4, "Choose the file and add the project", split(
        STATIC ? h("div", { class: "btnrow" }, earlyAccess("btn primary small"))
          : [h("label", { class: "field" }, h("span", { text: "Key file (.json)" }), file), fileNote,
            h("div", { class: "btnrow" }, check), result,
            append(form, h("label", { class: "field" }, h("span", { text: "Name in CostMap" }), name),
              h("div", { class: "btnrow" }, add, h("span", { class: "hint", text: "Checks access, adds the project and starts the first scan." })), addResult)],
        [h("p", { class: "hint", text: "The file is usually in your Downloads folder, named after the project." }), keychainNote(),
          h("p", { class: "hint", text: "Afterwards you can delete the downloaded file. To stop CostMap's access, delete the key in Google Cloud." })])));
  }

  function awsFlow() {
    return [existingProfileCard(),
      h("h2", { class: "flow-or", text: "Or create read-only access in AWS" }),
      setupSteps(),
      manualSetup()];
  }

  function upcloudFlow() {
    var result = h("div"), addResult = h("div");
    var name = h("input", { class: "input", type: "text", id: "up-name", name: "upcloud-account-name", autocomplete: "off", maxlength: "60", placeholder: "for example upcloud-main" });
    var token = h("input", { class: "input", type: "password", id: "up-token", name: "upcloud-token", autocomplete: "off", spellcheck: "false" });
    var add = h("button", { type: "submit", id: "up-add", class: "btn primary", text: "Add and scan", disabled: true });
    var check = h("button", { type: "button", id: "up-check", class: "btn", text: "Check access" });
    token.addEventListener("input", function () { add.disabled = true; clear(result); });
    check.addEventListener("click", function () {
      var t = token.value.trim();
      if (!t) { replace(result, h("p", { class: "notice err", role: "alert", text: "Paste an API token first." })); return; }
      check.disabled = true;
      replace(result, h("p", { class: "muted", role: "status", text: "Checking access…" }));
      api("POST", "/api/accounts/check", { provider: "upcloud", token: t }).then(function (id) {
        check.disabled = false;
        replace(result, identityBox(id));
        add.disabled = atLimit();
        if (!name.value && id && id.cloud_id) name.value = id.cloud_id;
      }, function (err) {
        check.disabled = false;
        replace(result, h("p", { class: "notice err", role: "alert", text: "Could not sign in to UpCloud: " + err.message }));
      });
    });
    var form = h("form", { class: "stack", novalidate: true, on: { submit: function (e) {
      e.preventDefault();
      addAccount({ provider: "upcloud", name: name.value.trim(), token: token.value.trim() }, addResult, add).then(function (acct) { if (acct) token.value = ""; });
    } } });
    var place = secretPlace(STATIC ? "keyring" : S.state && S.state.secret_backend);
    var open = STATIC ? earlyAccess("btn small")
      : h("a", { class: "btn", id: "up-open", href: UPCLOUD_TOKENS_URL, target: "_blank", rel: "noopener noreferrer", text: "Open the API tokens page" });
    return h("ol", { class: "steps-list" },
      step(1, "Create an API token", h("div", { class: "btnrow" }, open), h("p", { class: "hint", id: "up-advice", text: UPCLOUD_ADVICE })),
      step(2, "Paste it and add the account",
        STATIC ? h("div", { class: "btnrow" }, earlyAccess("btn primary small"))
          : [h("label", { class: "field" }, h("span", { text: "API token" }), token), h("div", { class: "btnrow" }, check), result,
            append(form, h("label", { class: "field" }, h("span", { text: "Name in CostMap" }), name),
              h("div", { class: "btnrow" }, add, h("span", { class: "hint", text: "The first scan starts right away." })), addResult)],
        h("p", { class: "hint", text: "Kept in " + place + ". Never shown again." })));
  }

  function canDemo() {
    var st = S.state || {};
    return (typeof st.demo_provider === "boolean" ? st.demo_provider : !!st.demo) && !accountsOf().some(function (a) { return a.provider === "demo"; });
  }

  function demoFlow() {
    var result = h("div");
    var btn = h("button", { type: "button", class: "btn primary", id: "demo-add", text: "Add the demo account and scan it" });
    btn.addEventListener("click", function () {
      btn.disabled = true;
      replace(result, h("p", { class: "muted", role: "status", text: "Adding the demo account…" }));
      api("POST", "/api/accounts", { provider: "demo", name: "Demo" }).then(function (res) {
        var id = res && res.account && res.account.id;
        return loadState().then(function () { return startScan(id ? [id] : null); });
      }, function (err) {
        btn.disabled = false;
        replace(result, h("p", { class: "notice err", role: "alert", text: "Could not add the demo account: " + err.message }));
      });
    });
    return h("div", { class: "card stack" }, h("p", { text: "Made-up resources. No cloud is contacted; does not count towards the plan." }), h("div", null, btn), result);
  }

  PAGES.add = function () {
    var p = S.route.provider;
    var demo = !!(S.state && S.state.demo === true);
    var titles = { aws: "Add an AWS account", upcloud: "Add an UpCloud account", gcp: "Add a Google Cloud project", demo: "Try with demo data" };
    var screen = h("div", { class: "page narrow" }, pageHead(titles[p] || "Add an account", "Prices come from public price lists. Nothing leaves this computer unless you ask the Advisor."));
    var limit = atLimit() && !demo;
    if (limit && p !== "demo") {
      append(screen, isOpen()
        ? h("p", { class: "notice warn", id: "limit-note" }, "The open edition connects " + accountsWord(((S.state || {}).plan || {}).max_accounts) + ". ", proLink())
        : h("p", { class: "notice warn", id: "limit-note", text: limitLine() + limitAction() }));
    }
    // "costmap demo" has no provider that could connect a real account: neither flow is offered there, nor the
    // IAM policy, which is for an AWS profile.
    if (STATIC) append(screen, demoNotice("static-add-note"));
    if (demo && p !== "demo" && !STATIC) {
      append(screen, h("p", { class: "notice", id: "demo-note", text: DEMO_NOTE }));
      replace($("main"), screen);
      return;
    }
    if (!p) {
      var choice = function (id, title, text, extra) {
        return h("li", null, h("a", { class: "card choice", href: "#/add/" + id, id: "add-" + id }, h("strong", { text: title }), h("span", { class: "hint", text: text }), extra || null));
      };
      var list = h("ul", { class: "choices" },
        choice("aws", "AWS", "Paste a read-only access key. 3 steps." + (inApp() ? " Or use the AWS CLI." : "")),
        choice("upcloud", "UpCloud", "Paste an API token. 2 steps."),
        choice("gcp", "Google Cloud", "Choose a read-only key file. 4 steps." + (inApp() ? " Or sign in with gcloud." : "")),
        canDemo() ? choice("demo", "Demo data", "Made-up resources. Free.") : null,
        COMING_SOON.map(function (name) {
          // Not a link and not focusable: a tile that says what is planned, never a way that fails.
          return h("li", null, h("div", { class: "card choice soon", "aria-disabled": "true", id: "soon-" + controlName(name) },
            h("strong", { text: name }), h("span", { class: "hint", text: "Coming soon" })));
        }));
      append(screen, list, h("p", { class: "hint", text: planLine() + " The demo account does not count." }));
      if (!accountsOf().length) append(screen, h("p", { class: "muted", text: "No account connected yet." }));
      replace($("main"), screen);
      return;
    }
    var helpFor = p === "aws" || p === "gcp" || p === "upcloud" ? p : "";
    append(screen, h("p", { class: "add-back" }, h("a", { href: "#/add", text: "← Choose another provider" }),
      helpFor ? h("a", { href: "#help-box", class: "add-help-link", id: "add-help-link", on: { click: function (e) { e.preventDefault(); var b = $("help-box"); if (b) b.scrollIntoView({ block: "start" }); } } , text: "Need help? We connect it with you" }) : null));
    var awsAuto = ((S.state && S.state.aws_profiles) || []).length > 0;
    var steps;
    if (p === "aws") steps = modeFlow("aws", awsManualFlow, awsFlow, "Use the AWS CLI on this Mac: a profile you have, or a read-only role created in one click.",
      "Already use the AWS CLI? Run costmap accounts add aws --profile NAME in a terminal.", awsAuto);
    else if (p === "upcloud") steps = upcloudFlow();
    else if (p === "gcp") steps = modeFlow("gcp", gcpManualFlow, gcpFlow, "Sign in with your Google account through gcloud on this Mac.",
      "Already use gcloud? Run costmap accounts add gcp in a terminal.", false);
    else steps = canDemo() ? demoFlow() : h("p", { class: "notice", text: "The demo account is already connected." });
    if (helpFor) {
      screen.className = "page add-page";
      var mode = p === "upcloud" ? "manual" : modeOf(p, p === "aws" && awsAuto);
      append(screen, h("div", { class: "add-layout" },
        h("div", { class: "add-main stack" }, steps),
        h("aside", { class: "add-side", "aria-label": "Help and instructions" }, helpBox(helpFor),
          h("div", { class: "guide", id: "add-guide" }, h("h2", { text: "Step by step" }), guideFor(p, mode)))));
    } else append(screen, steps);
    replace($("main"), screen);
  };
  function enterAdvisor() {
    renderAdvisor();
    var plan = (S.state && S.state.plan) || {};
    var adv = (S.state && S.state.advisor) || {};
    if (plan.ai && adv.available && hasScan() && !S.advisor.preview && !S.advisor.loading && !S.advisor.advice) loadPreview();
  }

  function loadPreview() {
    var a = S.advisor;
    a.loading = true; a.previewErr = null;
    renderAdvisor();
    var redact = !a.include;
    api("GET", "/api/advisor/preview?redact=" + (redact ? "true" : "false")).then(function (p) {
      if (redact !== !a.include) return;
      a.preview = p || {};
    }, function (err) { a.previewErr = err; a.preview = null; }).then(function () {
      a.loading = false;
      if (S.route.page === "advisor") renderAdvisor();
    });
  }

  function runAdvisor() {
    var a = S.advisor;
    a.asking = true; a.err = null;
    renderAdvisor();
    api("POST", "/api/advisor/run", { consent: true, redact: !a.include }).then(function (advice) {
      a.advice = advice || {};
      a.adviceDate = S.tree ? fmtDate(S.tree.scan_time) : "";
    }, function (err) { a.err = err; }).then(function () {
      a.asking = false;
      if (S.route.page === "advisor") { renderAdvisor(); $("main").focus(); }
      announce(a.err ? "No answer." : "The answer is ready.");
    });
  }

  // adviceItem is one item of an AI answer: its title, the saving CostMap computed for it and the confidence on one
  // line; resources, evidence, steps and risk folded under it.
  function adviceItem(it) {
    var saving = it.saving_micro > 0 && it.saving_kind !== "none";
    var head = h("div", { class: "ai-head" }, h("h4", { class: "ai-title", text: it.title || "Advice" }),
      saving ? h("span", { class: "chip neutral nb", title: "Computed by CostMap from list prices, not by the AI model.", text: "up to " + fmtMicro(it.saving_micro, it.currency) + " a month" }) : null,
      it.confidence ? h("span", { class: "badge plain", text: it.confidence + " confidence" }) : null,
      it.question ? h("span", { class: "badge good", text: it.question === "utilisation" ? "usage" : it.question === "optimise" ? "cost" : it.question }) : null);
    var more = h("details", { class: "ai-more" }, h("summary", { text: it.steps && it.steps.length ? plural(it.steps.length, "step", "steps") + ", evidence and risk" : "Evidence" }));
    var ids = it.resources || [], names = it.names || [];
    if (ids.length) {
      var p = h("p", null, h("strong", { text: "Resources: " }));
      ids.forEach(function (id, i) {
        if (i) append(p, ", ");
        append(p, h("a", { href: href("resource", id), text: names[i] || id }));
      });
      append(more, p);
    }
    if (it.evidence) append(more, h("p", null, h("strong", { text: "Evidence: " }), it.evidence));
    if (it.steps && it.steps.length) {
      var ol = h("ol");
      it.steps.forEach(function (x) { ol.appendChild(h("li", { text: x })); });
      append(more, ol);
    }
    if (it.risk) append(more, h("p", null, h("strong", { text: "Risk: " }), it.risk));
    append(more, h("p", { class: "hint", text: saving ? "Possible saving: up to " + fmtMicro(it.saving_micro, it.currency) + " per month, computed by CostMap from list prices, not by the AI model." : "No saving computed for this item." }));
    return h("article", { class: "card item" }, head, more);
  }


  function renderAdvisor() {
    var a = S.advisor;
    var plan = (S.state && S.state.plan) || {};
    var adv = (S.state && S.state.advisor) || {};
    var hadFocus = !!document.activeElement && document.activeElement.id === "adv-include";
    var screen = h("div", { class: "page narrow" }, pageHead("Advisor", "An AI review of the whole scan. Per resource: its Findings tab."));
    var done = function () { replace($("main"), screen); };
    if (STATIC) {
      append(screen, h("div", { class: "card" },
        h("p", { text: "Advisor is part of CostMap Pro. It answers two questions from your scan: where can cost come down, and are your servers really used?" }),
        h("p", { class: "hint", text: "Nothing is sent before you see what would be sent." }),
        demoCta(),
        h("div", { class: "btnrow" }, h("a", { class: "btn", href: "#/findings", text: "Show findings" }))));
      return done();
    }
    if (isOpen()) {
      append(screen, h("div", { class: "card" },
        h("p", { text: "The Advisor answers two questions from your scan: where can cost come down, and are your servers really used? It is not part of the open edition." }),
        h("p", { id: "adv-pro" }, proLink()),
        h("p", { class: "hint", text: "The open edition sends nothing to an AI service." }),
        h("div", { class: "btnrow" }, h("a", { class: "btn", href: "#/findings", text: "Show findings" }))));
      return done();
    }
    if (!plan.ai) {
      append(screen, h("div", { class: "card" },
        h("p", { text: "Advisor is part of CostMap Pro. It answers two questions from your scan: where can cost come down, and are your servers really used?" }),
        h("p", { class: "hint", text: plan.name === "pro" ? "This licence key does not include the Advisor. Nothing is sent." : "Nothing is sent on the free plan." }),
        h("div", { class: "btnrow" }, h("a", { class: "btn primary", href: "#/settings", text: "Enter a licence key" }), h("a", { class: "btn", href: "#/findings", text: "Show findings" }))));
      return done();
    }
    if (!adv.available) {
      append(screen, h("p", { class: "notice warn", text: "The Advisor is not available: " + (adv.reason || "no AI backend is configured.") }));
      return done();
    }
    if (!hasScan()) {
      append(screen, h("div", { class: "empty card" }, h("strong", { text: "No scan yet." }), h("p", { text: "The Advisor reads a scan. Run one first." })));
      return done();
    }
    if (a.asking) { append(screen, h("p", { class: "muted", role: "status", text: "Asking…" })); return done(); }
    if (a.advice) {
      var ad = a.advice;
      if (ad.summary) append(screen, h("p", { text: ad.summary }));
      var items = ad.items || [];
      if (!items.length) append(screen, h("p", { class: "muted", text: "The answer contains no items." }));
      items.forEach(function (it) { append(screen, adviceItem(it)); });
      if (ad.dropped > 0) append(screen, h("p", { class: "notice warn", text: plural(ad.dropped, "item was", "items were") + " removed because " + (ad.dropped === 1 ? "it" : "they") + " cited ids or numbers that are not in the scan." }));
      append(screen, h("p", { class: "hint", text: "Written by an AI model from the scan" + (a.adviceDate ? " of " + a.adviceDate : "") + ". Check before acting." }));
      append(screen, h("p", { class: "hint", text: [ad.model ? "Model " + ad.model : "", fmtNumber(ad.input_tokens || 0, 0) + " input and " + fmtNumber(ad.output_tokens || 0, 0) + " output tokens", typeof ad.cost_usd === "number" ? "about " + fmtUnitPrice(ad.cost_usd, "USD") + " at list price" : ""].filter(Boolean).join(" · ") }));
      append(screen, h("div", null, h("button", { type: "button", class: "btn", text: "Ask again", on: { click: function () { a.advice = null; a.preview = null; enterAdvisor(); } } })));
      return done();
    }
    var card = h("div", { class: "card" }, h("h2", { text: "Send scan data to the AI service?" }));
    var dest = (a.preview && a.preview.destination) || (adv.backend === "cli" ? "the local Claude Code program" : "the AI service");
    append(card, h("p", { text: "Kinds, types, sizes, zones, states, costs and usage go to " + dest + "." }));
    append(card, h("label", { class: "check" }, h("input", { type: "checkbox", id: "adv-include", name: "include-names", checked: a.include, on: { change: function (e) { a.include = e.target.checked; a.preview = null; loadPreview(); } } }),
      h("span", null, "Include resource names", h("span", { class: "hint", text: a.include ? " Names, ids, addresses and tags are sent." : " Off: placeholders instead." }))));
    if (a.loading) append(card, h("p", { class: "muted", role: "status", text: "Preparing what would be sent…" }));
    else if (a.previewErr) append(card, h("p", { class: "notice err", role: "alert", text: "Could not prepare the request: " + a.previewErr.message }), h("div", null, h("button", { type: "button", class: "btn", text: "Try again", on: { click: loadPreview } })));
    else if (a.preview) {
      var p = a.preview;
      append(card, kv([
        ["Goes to", p.destination], ["Model", p.model],
        ["Size", previewSize(p)],
        ["Cost of this question", previewCost(p)],
        ["Names", p.redacted ? "replaced by placeholders" : "sent as they are"]]));
      append(card, h("details", { id: "adv-exact" }, h("summary", { text: "Show exactly what is sent" }),
        h("h3", { text: "Instructions to the model" }), h("pre", { class: "code", tabindex: "0", text: p.system || "" }),
        h("h3", { text: "Scan data" }), h("pre", { class: "code", tabindex: "0", text: p.payload || "" })));
      append(card, h("div", { class: "btnrow" }, h("button", { type: "button", class: "btn primary", id: "adv-send", text: "Send and ask", on: { click: runAdvisor } }), h("span", { class: "hint", text: "Nothing is sent before this." })));
    }
    if (a.err) append(card, h("p", { class: "notice err", role: "alert", text: "No answer: " + a.err.message }));
    append(screen, card);
    if (!a.err && !a.loading) append(screen, h("p", { class: "muted", text: "Ask about this scan." }));
    done();
    if (hadFocus && $("adv-include")) $("adv-include").focus();
  }

  // settingsBlocked answers a change on the Settings page of the static demo: the page is drawn again as it was
  // (a radio button goes back to the saved choice) with the demo message where the result would be.
  function settingsBlocked(where) {
    var keep = document.activeElement && document.activeElement.id;
    S.demoBlocked = where;
    renderSettings();
    S.demoBlocked = "";
    if (keep && $(keep)) $(keep).focus();
  }

  // gcpSettingsCard lets the quota project of each Google Cloud account be changed after it was added: the project
  // where the Cloud Billing API (the price catalog) and the other APIs are enabled for requests with user
  // credentials. Null without Google Cloud accounts.
  function gcpSettingsCard(st) {
    var accts = (st.accounts || []).filter(function (a) { return a.provider === "gcp"; });
    if (!accts.length) return null;
    var card = h("div", { class: "card", id: "gcp-settings" }, h("h2", { text: "Google Cloud" }),
      h("p", { class: "hint", text: "Quota project: with your own Google account, API calls are counted against it, and the Cloud Billing API (the price catalog) must be enabled there. Use a project of your own to leave the scanned project unchanged. Empty: the scanned project (or, if Google refuses that, the quota project of your gcloud sign-in)." }));
    accts.forEach(function (a) {
      var id = controlName(a.id);
      var input = h("input", { class: "input", type: "text", id: "gcp-quota-" + id, name: "gcp-quota-" + id, autocomplete: "off", spellcheck: "false", maxlength: "100",
        placeholder: a.gcp_project || "the scanned project", value: a.gcp_quota_project || "" });
      var note = h("div");
      append(card, h("form", { class: "stack", novalidate: true, on: { submit: function (e) {
        e.preventDefault();
        if (STATIC) { settingsBlocked("accounts"); return; }
        var q = input.value.trim();
        if (q && !/^([a-z0-9][a-z0-9.-]*[a-z0-9]:)?[a-z][a-z0-9-]{4,28}[a-z0-9]$/.test(q)) { replace(note, h("p", { class: "notice err", role: "alert", text: "A project id has 6 to 30 lowercase letters, digits and hyphens." })); return; }
        api("PUT", "/api/accounts/" + encodeURIComponent(a.id), { gcp_quota_project: q }).then(function () {
          a.gcp_quota_project = q;
          replace(note, h("p", { class: "notice ok", role: "status", text: "Saved. The next scan reads the prices again with this quota project." }));
        }, function (err) { replace(note, h("p", { class: "notice err", role: "alert", text: "Could not save: " + err.message })); });
      } } }, h("label", { class: "field" }, h("span", { text: (a.name || a.id) + " (project " + (a.gcp_project || a.cloud_id || "") + "): quota project" }), input),
        h("div", null, h("button", { type: "submit", class: "btn", id: "gcp-quota-save-" + id, text: "Save quota project" })), note));
    });
    return card;
  }

  // billedSettingsCard holds the switches of "Billed vs estimate" (CostMap Pro): for each AWS account whether Cost
  // Explorer is read on a scan, and for each Google Cloud account its Cloud Billing export table. UpCloud's billing
  // summary is read without a switch. Null without AWS or Google Cloud accounts and in the static demo.
  function billedSettingsCard(st) {
    var accts = (st.accounts || []).filter(function (a) { return a.provider === "aws" || a.provider === "gcp"; });
    if (!accts.length || STATIC) return null;
    var card = h("div", { class: "card", id: "billed-settings" }, h("div", { class: "card-head" }, h("h2", { text: "Billed vs estimate" }), h("span", { class: "pro-tag", text: "Pro" })),
      h("p", { class: "hint", text: "What the provider billed, next to CostMap's estimate. UpCloud's billing summary is read on every scan; AWS and Google Cloud only where you switch it on here." }));
    if (isOpen()) { append(card, h("p", null, proLink("billed-settings-pro"))); return card; }
    accts.forEach(function (a) {
      var id = controlName(a.id);
      var note = h("div");
      var fail = function (err) { replace(note, h("p", { class: "notice err", role: "alert", text: "Could not save: " + err.message })); };
      if (a.provider === "aws") {
        var box = h("input", { type: "checkbox", id: "ce-" + id, name: "cost-explorer-" + id, checked: !!a.cost_explorer, on: { change: function () {
          var on = box.checked;
          api("PUT", "/api/accounts/" + encodeURIComponent(a.id), { cost_explorer: on }).then(function () {
            a.cost_explorer = on; S.billed = {};
            replace(note, h("p", { class: "notice ok", role: "status", text: on ? "Saved. The next scan asks Cost Explorer twice (about $0.02, billed by AWS). The profile needs ce:GetCostAndUsage." : "Saved. Cost Explorer is not asked." }));
          }, function (err) { box.checked = !on; fail(err); });
        } } });
        append(card, h("div", { class: "stack" }, h("label", { class: "check" }, box, h("span", null, (a.name || a.id) + ": Read billed amounts from Cost Explorer (about $0.02 per scan, billed by AWS)")),
          h("p", { class: "hint", text: "Needs the optional statement CostMapBilledAmounts (ce:GetCostAndUsage): costmap policy billed." }), note));
        return;
      }
      var input = h("input", { class: "input", type: "text", id: "bq-table-" + id, name: "bq-table-" + id, autocomplete: "off", spellcheck: "false", maxlength: "400",
        placeholder: "project.dataset.gcp_billing_export_v1_XXXX", value: a.gcp_billing_table || "" });
      append(card, h("form", { class: "stack", novalidate: true, on: { submit: function (e) {
        e.preventDefault();
        var t = input.value.trim();
        if (t && !/^([a-z0-9][a-z0-9.-]*[a-z0-9]:)?[a-z][a-z0-9-]{4,28}[a-z0-9]\.[A-Za-z0-9_]+\.[A-Za-z0-9_]+$/.test(t)) { replace(note, h("p", { class: "notice err", role: "alert", text: "Enter the table as project.dataset.table." })); return; }
        api("PUT", "/api/accounts/" + encodeURIComponent(a.id), { gcp_billing_table: t }).then(function () {
          a.gcp_billing_table = t; S.billed = {};
          replace(note, h("p", { class: "notice ok", role: "status", text: t ? "Saved. Each scan runs one read-only query of this table (a dry run first)." : "Saved. The billing export is not read." }));
        }, fail);
      } } }, h("label", { class: "field" }, h("span", { text: (a.name || a.id) + " (project " + (a.gcp_project || a.cloud_id || "") + "): Cloud Billing export table in BigQuery" }), input),
        h("p", { class: "hint", text: "Needs bigquery.jobs.create in the quota project (else the scanned project) and bigquery.tables.getData on the table. BigQuery bills the bytes read beyond the free TiB a month; CostMap refuses a query above 10 GiB." }),
        h("div", null, h("button", { type: "submit", class: "btn", id: "bq-table-save-" + id, text: "Save export table" })), note));
    });
    return card;
  }

  function renderSettings() {
    var st = S.state || {};
    var settings = st.settings || {};
    var plan = st.plan || {};
    var blocked = function (where) { return STATIC && S.demoBlocked === where ? demoNotice() : null; };
    var note = h("div", null, blocked("general"));
    function save(patch, okText) {
      if (STATIC) {
        // The currency is a choice of what is shown, as the switch in the header; everything else would be saved.
        if (patch.currency && Object.keys(patch).length === 1) setCurrency(patch.currency);
        else settingsBlocked("general");
        return Promise.resolve();
      }
      var next = Object.assign({}, S.state.settings || {}, patch);
      return api("PUT", "/api/settings", next).then(function (saved) {
        S.state.settings = saved || next;
        replace(note, h("p", { class: "notice ok", role: "status", text: okText }));
        if (patch.currency) { S.state.currency = S.state.settings.currency; S.currency = displayCurrency(S.state); renderHeader(); dropAmounts(); S.detail = { id: "", seq: S.detail.seq + 1 }; loadTree(); }
      }, function (err) { replace(note, h("p", { class: "notice err", role: "alert", text: "Could not save: " + err.message })); });
    }
    var radio = function (group, value, label, hint, current, onPick) {
      return h("label", { class: "check" }, h("input", { type: "radio", name: group, id: group + "-" + controlName(value), value: value, checked: current === value, on: { change: function () { onPick(value); } } }),
        h("span", null, label, hint ? h("span", { class: "hint", text: " " + hint }) : null));
    };
    var regions = h("input", { class: "input", type: "text", id: "set-regions", name: "regions", autocomplete: "off", spellcheck: "false", placeholder: "all regions", value: (settings.regions || []).join(", ") });
    var general = h("div", { class: "card" }, h("h2", { text: "Display and scanning" }),
      h("fieldset", { class: "stack" }, h("legend", { text: "Currency" }),
        radio("cur", "EUR", "EUR", "", S.currency, function (v) { save({ currency: v }, "Saved. Amounts are shown in " + v + "."); }),
        radio("cur", "USD", "USD", "", S.currency, function (v) { save({ currency: v }, "Saved. Amounts are shown in " + v + "."); }),
        radio("cur", "native", "Native", "Each account in its own currency.", S.currency, function (v) { save({ currency: v }, "Saved. Amounts are shown in " + currencyWords(v) + "."); }),
        h("p", { class: "hint", text: "Converted amounts carry “≈” (ECB reference rate)." })),
      h("fieldset", { class: "stack" }, h("legend", { text: "Metrics" }),
        radio("met", "all", "All", "Needed for idle and oversized findings.", settings.metrics, function (v) { save({ metrics: v }, "Saved. Applies from the next scan."); }),
        radio("met", "cost", "Only what prices need", "No utilisation.", settings.metrics, function (v) { save({ metrics: v }, "Saved. Applies from the next scan."); }),
        radio("met", "off", "Off", "Usage-based lines are not priced.", settings.metrics, function (v) { save({ metrics: v }, "Saved. Applies from the next scan."); }),
        h("p", { class: "hint", text: "Never GetMetricData. Cost Explorer only where you switch it on (CostMap Pro, Billed vs estimate)." })),
      h("form", { class: "stack", novalidate: true, on: { submit: function (e) {
        e.preventDefault();
        var list = regions.value.split(/[\s,]+/).map(function (x) { return x.trim(); }).filter(Boolean);
        save({ regions: list }, list.length ? "Saved. The next scan reads " + plural(list.length, "region", "regions") + "." : "Saved. The next scan reads all regions.");
      } } }, h("label", { class: "field" }, h("span", { text: "Regions to scan (comma-separated; empty means all)" }), regions),
        h("div", null, h("button", { type: "submit", class: "btn", text: "Save regions" }))),
      note);

    var licNote = h("div", null, blocked("licence"));
    var gcpCard = gcpSettingsCard(st);
    var edition = h("div", { class: "card", id: "edition" }, h("h2", { text: "Edition" }),
      h("p", null, h("strong", { text: "Open edition: " }), accountsWord(plan.max_accounts) + ", no AI Advisor. The demo account does not count."),
      h("p", null, "More accounts and the AI Advisor: ", proLink("edition-pro")),
      h("p", { class: "hint", text: "The open edition makes no request of its own besides the cloud APIs and the ECB exchange rate." }));
    var planText = plan.name === "pro"
      ? "CostMap Pro: up to " + plan.max_accounts + " accounts" + (plan.ai ? ", AI Advisor" : "") + "."
      : planLine() + " The demo account does not count.";
    var lic = h("div", { class: "card" }, h("h2", { text: "Licence" }), h("p", null, h("strong", { text: "Plan: " }), planText));
    if (plan.customer || plan.expires) append(lic, kv([["Issued to", plan.customer], ["Expires", fmtDate(plan.expires)]]));
    if (plan.problem) append(lic, h("p", { class: "notice err", role: "alert", text: "The stored key was not accepted: " + plan.problem }));
    var key = h("textarea", { class: "input", id: "lic-key", name: "licence-key", autocomplete: "off", spellcheck: "false", rows: "3", placeholder: "CM1.…" });
    append(lic, h("form", { class: "stack", novalidate: true, on: { submit: function (e) {
      e.preventDefault();
      if (STATIC) { settingsBlocked("licence"); return; }
      var k = key.value.trim();
      if (!k) { replace(licNote, h("p", { class: "notice err", role: "alert", text: "Paste a licence key first." })); return; }
      api("POST", "/api/license", { key: k }).then(function () {
        return loadState().then(function () { renderSettings(); announce("Licence key saved."); });
      }, function (err) {
        var same = err.code === "network" ? err.message : "This key is not valid." + (err.message && err.message !== "This key is not valid." && err.code !== "bad_request" ? " " + err.message : "");
        replace(licNote, h("p", { class: "notice err", role: "alert", text: same }));
      });
    } } }, h("label", { class: "field" }, h("span", { text: "Licence key" }), key),
      h("p", { class: "hint", text: "The key is checked on this computer. No request is made." }),
      h("div", { class: "btnrow" }, h("button", { type: "submit", class: "btn primary", id: "lic-save", text: "Save key" }),
        plan.name === "pro" || plan.problem ? confirmButton("Remove key", "Go back to the free plan?", "Remove key", function () {
          api("DELETE", "/api/license").then(function () { return loadState().then(function () { renderSettings(); announce("Licence key removed."); }); }, function (err) { replace(licNote, h("p", { class: "notice err", role: "alert", text: "Could not remove the key: " + err.message })); });
        }) : null), licNote));

    var dataNote = h("div", null, blocked("data"));
    var data = h("div", { class: "card" }, h("h2", { text: "Stored data" }),
      h("p", { class: "hint", text: "Scans are stored on this computer only. Deleting them keeps the connected accounts." }),
      confirmButton("Delete all scan data", "Delete every stored scan?", "Delete", function () {
        if (STATIC) { settingsBlocked("data"); return; }
        api("POST", "/api/data/delete", {}).then(function () {
          S.tree = null; S.findings.data = null; S.advisor.advice = null; S.advisor.preview = null; S.hist = {}; S.detail = { id: "", seq: S.detail.seq + 1 };
          replace(dataNote, h("p", { class: "notice ok", role: "status", text: "All scan data was deleted." }));
          return loadState().then(loadTree);
        }, function (err) { replace(dataNote, h("p", { class: "notice err", role: "alert", text: "Could not delete: " + err.message })); });
      }), dataNote);

    replace($("main"), h("div", { class: "page narrow" }, pageHead("Settings", ""), STATIC ? demoNotice("static-settings-note") : null, accountsCard(blocked("accounts")), gcpCard, billedSettingsCard(st), general, isOpen() ? edition : lic, data, exportCard(),
      h("p", { class: "hint", text: "CostMap " + (st.version || "") + ". Read-only. Estimates at list prices; not an invoice." })));
  }

  // accountsCard lists the connected accounts in Settings, where one is removed. notice is the demo message of the
  // static demo after a button of the card was pressed.
  function accountsCard(notice) {
    var box = h("section", { class: "card", id: "acct-list" }, h("div", { class: "card-head" }, h("h2", { text: "Connected accounts" }), h("a", { class: "btn small", href: "#/add", text: "Add an account" })));
    if (notice) append(box, notice);
    var list = accountsOf();
    if (!list.length) append(box, h("p", { class: "muted", text: "No account connected yet." }));
    list.forEach(function (a) {
      var actions = h("div", { class: "btnrow" });
      if (!a.locked && !a.scanning && !anyScanning()) append(actions, h("button", { type: "button", class: "btn small", text: "Scan", "aria-label": "Scan " + (a.name || a.id), on: { click: function () { if (STATIC) settingsBlocked("accounts"); else startScan([a.id]); } } }));
      append(actions, confirmButton("Remove", "Remove " + (a.name || a.id) + " and its stored scans?", "Remove", function () {
        if (STATIC) { settingsBlocked("accounts"); return; }
        api("DELETE", "/api/accounts/" + encodeURIComponent(a.id)).then(function () { announce("Account removed."); S.tree = null; return refreshAll(); }, function (err) { showBanner("Could not remove the account: " + err.message); });
      }));
      append(box, h("div", { class: "acct" }, h("div", { class: "who" }, h("a", { class: "nm strong", href: href("overview", a.id), text: a.name || a.id }), h("div", { class: "hint", text: accountFacts(a, now(), STATIC).join(" · ") })), actions));
    });
    append(box, h("p", { class: "hint", text: planLine() + (atLimit() ? " " + limitLine() : "") + " The demo account does not count." }));
    return box;
  }

  function exportCard() {
    return h("section", { class: "card" }, h("h2", { text: "Export" }),
      h("p", { class: "hint", text: "Contains resource names and IP addresses." }),
      h("div", { class: "btnrow" },
        h("a", { class: "btn small", href: exportHref(MODE, "csv"), download: "costmap.csv", text: "CSV, one row per cost line" }),
        h("a", { class: "btn small", href: exportHref(MODE, "json"), download: "costmap.json", text: "JSON, the tree and the scans" }),
        h("a", { class: "btn small", href: exportHref(MODE, "lines-json"), download: "costmap-lines.json", text: "JSON, one row per cost line" })));
  }

  PAGES.advisor = renderAdvisor;
  PAGES.settings = renderSettings;

  /* ------------------------------------------------------------------ start */

  function boot() {
    if (STATIC) startStatic();
    wireHeader();
    window.addEventListener("hashchange", route);
    var resizeTimer = 0;
    window.addEventListener("resize", function () { clearTimeout(resizeTimer); resizeTimer = setTimeout(drawOverTime, 120); }, { passive: true });
    document.addEventListener("keydown", function (e) {
      if (e.key !== "/" || e.ctrlKey || e.metaKey || e.altKey) return;
      var t = e.target;
      if (t && (t.tagName === "INPUT" || t.tagName === "TEXTAREA" || t.tagName === "SELECT" || t.isContentEditable)) return;
      var s = $("list-search");
      if (s) { e.preventDefault(); s.focus(); s.select(); }
    });
    loadState().then(function () {
      // The static demo has no scan that could report progress: no event stream.
      if (!STATIC) connectEvents();
      route();
      return loadTree();
    }).catch(function (err) {
      if (S.dead) return;
      replace($("main"), h("div", { class: "empty", role: "alert" }, h("strong", { text: STATIC ? "Could not load the demo." : "Could not reach CostMap." }), h("p", { text: err.message }),
        h("button", { type: "button", class: "btn", text: "Try again", on: { click: function () { location.reload(); } } })));
    });
  }

  if (document.readyState === "loading") document.addEventListener("DOMContentLoaded", boot); else boot();
})();
