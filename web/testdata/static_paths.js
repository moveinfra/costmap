// Prints, as JSON, which file app.js reads in the static demo for every GET request the page can make about the
// demo described by an index (data/index.json of a bundle). The requests are built the way app.js builds them
// (loadState, loadTree, loadFindings, loadGaps, policyBlock, openDetail, loadAccountHistory, the export links).
// Run by cmd/costmap/export_test.go: node static_paths.js <app.js> <data/index.json>
"use strict";
const fs = require("node:fs");
const path = require("node:path");
const p = require(path.resolve(process.argv[2]));
const index = JSON.parse(fs.readFileSync(process.argv[3], "utf8"));
const out = [];
const add = (kind, api, id, cur) => {
  const plan = p.requestPlan(p.STATIC_MODE, "GET", api, undefined, index);
  out.push({ kind, api, id: id || "", cur: cur || "", file: plan.url || "", missing: !!plan.missing });
};
add("state", "/api/state");
add("gaps", "/api/gaps");
add("policy", "/api/policy");
for (const f of ["csv", "json", "lines-json"]) out.push({ kind: "export", api: "export " + f, id: "", cur: "", file: p.exportHref(p.STATIC_MODE, f), missing: false });
for (const cur of index.currencies) {
  const c = encodeURIComponent(p.currencyParam(cur));
  add("view", "/api/view?currency=" + c, "", cur);
  add("findings", "/api/findings?currency=" + c, "", cur);
  for (const id of Object.keys(index.resources)) {
    add("resource", "/api/resource?id=" + encodeURIComponent(id) + "&currency=" + c, id, cur);
    add("history", "/api/history?id=" + encodeURIComponent(id) + "&currency=" + c, id, cur);
  }
  for (const id of Object.keys(index.accounts)) add("account", "/api/history?account=" + encodeURIComponent(id) + "&currency=" + c, id, cur);
}
console.log(JSON.stringify(out));
