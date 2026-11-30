# Security policy

## Reporting a vulnerability

Please report security issues privately, not in public issues:

- GitHub: **Security → Report a vulnerability** on this repository, or
- email **hello@moveinfra.eu** with "security" in the subject.

Include the version (`costmap version`), how to reproduce, and the impact you see. We reply within 3 working days and
keep you updated until a fix is released. We credit reporters in the release notes unless you ask us not to.

## Supported versions

Fixes go into the latest release. Download it from the releases page and check it against `SHA256SUMS`.

## What CostMap can and cannot do

Useful when you assess its risk:

- **Cloud access:** read-only. On AWS it uses a named profile of the shared AWS configuration and only the actions in
  `docs/iam-policy.json` (List, Describe, Get, CloudWatch `GetMetricStatistics` and `ListMetrics`, the Price List
  API). On UpCloud it sends GET requests only; UpCloud tokens cannot be limited to read-only, so give the token an
  expiry and an allowed IP range.
- **Secrets:** an UpCloud token is kept in the system keychain (or stays in the environment variable you named).
  CostMap does not read AWS key files itself and stores no AWS keys. Tokens are removed from every error text before
  it is shown or stored.
- **Network:** the cloud APIs, the AWS Price List API and the daily ECB reference rate file. No telemetry, no update
  check, no licence server.
- **Local page:** listens on `127.0.0.1` only, with an exact Host allow-list, a single-use sign-in link, an HttpOnly
  SameSite=Strict session cookie, cross-origin protection and a strict Content-Security-Policy.
- **Data at rest:** the data directory (mode 0700, files 0600) holds the connected accounts (no secrets) and the last
  scans: resource names, identifiers, configuration facts and estimates.
