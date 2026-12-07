# `npm audit` and related CI checks

The `api` and `portal` directories each contain npm projects:

- `api`: used for generating Swagger, Go API models, and dev/test SDK clients from TypeSpec
- `portal`: see [portalv2.md](portalv2.md)

We have a [CI check](../.github/workflows/npm-audit.yml) that runs `npm audit` in both directories and errors out if there are any high or critical level vulnerabilities. It's important to keep vulnerabilities out of the SRE portal since we run it in production. The `api` project is less important since we don't run it in prod, but we do still run the generation targets in CI to check for diffs ([see here](../.github/workflows/ci-api-swagger-diff.yml)).

If you have a PR open that's blocked by the npm audit check, try running an `npm audit fix` in the offending directory. If that fixes the problem, you can either push the updated `package-lock.json` to your existing PR branch or open a new PR. Use your best judgment based on the size and complexity of your PR. If the fix is non-trivial and requires more work than simply running `npm audit fix`, it's probably best to put it in a separate PR.
