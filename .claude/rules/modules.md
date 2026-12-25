---
paths:
  - "modules.json"
  - "modules.go"
  - "modules_test.go"
  - ".github/pins.json"
  - "cmd/modules-check/**"
  - "internal/packages/**"
  - ".github/modules.sh"
  - ".github/workflows/withdrawals.yml"
---

# The packages of modules: `modules.json`

`modules.json` pins the release of `modules` whose packages the image holds, and the digest of its index. `just ci-modules`, which needs the network, is the job "Modules" of CI: it verifies the signature of the pinned release's index with `just -f spec/justfile release-verify`, then `cmd/modules-check` holds its digest, a release no older than main's and no current version lost but by a withdrawal; it lays the packages by `api packages` and runs the test of the pinned release, `TestThePinnedReleaseIsLearnedOn` of `internal/learning`, on them; and it checks the `.proto` files of `learner-model` the export carries. `just pin-modules <tag> <folder>` writes `modules.json` from a release's signed index, then runs `just ci-modules`; spec's `xrepo ship` runs it by `.github/pins.json`, and its test is in `modules_test.go`. A task that touches `modules.json`, the reading or the laying of packages, `pin-modules` or `cmd/modules-check` ends with it green.

`just ci-withdrawals` is the daily job "Withdrawals": it verifies the signature of the newest release of `modules` and fails while its index withdraws a version that the pinned release gives, or a task that the pinned index does not withdraw, naming each, until `modules.json` pins a release that marks it. A task that touches it runs it once by hand.
