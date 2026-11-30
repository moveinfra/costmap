// Prints, as JSON, what app.js hands to fetch for a request without a body. Run by server_test.go:
// node request_shape.js <app.js> <METHOD>...
"use strict";
const path = require("node:path");
const p = require(path.resolve(process.argv[2]));
console.log(JSON.stringify(process.argv.slice(3).map((m) => p.requestOptions(m, undefined))));
