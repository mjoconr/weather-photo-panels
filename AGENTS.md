# weather-photo-panels agent policy

## Main-only builds, deploys and publishes

Every build, deploy and publish path checks that the commit is an ancestor of
`origin/main` after `git fetch origin` (`git merge-base --is-ancestor SHA
origin/main`). The shared guards are:

- `firmware/scripts/main-guard.sh` (this repo; used by firmware build/flash and
  `server/galah/Makefile`).
- `agent-comms/scripts/main_guard.py` (used by the VM 202 wrappers).

## Approved deploy and publish paths

- **Galah server deploy to VM 103:** `agent-comms/scripts/galah-deploy` only
  (`--dry-run` first; live deploy needs Mike's direct OK in his OpenCode
  session).
- **Panel firmware OTA publish:** `agent-comms/scripts/weather-publish` only,
  and only to galah's `test` channel. Stable is never published by an agent.

## Retired paths

- Direct use of `server/galah/deploy/install.sh` on VM 103 is **retired** for
  fleet work and refuses unless `GALAH_ALLOW_DIRECT_INSTALL=1` is set for a
  bootstrap/emergency install. Use `galah-deploy`.
- The galah `/admin/firmware` upload page is **retired** for fleet panels and
  shows a warning banner. Use `weather-publish` on VM 202 (test channel only);
  the page is recovery/bootstrap only.

## Test builds

- Test mode (`firmware/scripts/build.sh --test-build` / `WEATHER_TEST_BUILD=1`
  and `firmware/scripts/flash.sh --test-build`) is allowed **only** for USB
  flashing and for `weather-publish` to galah's **test** channel.
- Test mode is **never** allowed for stable or for galah server builds/deploys
  (`galah-build`, `galah-deploy`, `server/galah/Makefile`, `install.sh`).
- Test builds add a `-test` suffix to the firmware version string and log the
  actual SHA and branch.

## Rollback, hotfix and development builds

- **Rollback:** target a commit that is already on `origin/main`; the guards
  allow any ancestor of main (for example `7652f37`). No bypass is needed.
- **Hotfix:** merge to `main` through the broker with Mike's approval, then use
  the guarded build/deploy paths. There is no hotfix bypass.
- **Pre-merge development builds:** the normal firmware build refuses an
  unmerged commit. Use `--test-build` only for local USB testing or a test
  channel OTA; a release artifact cannot be staged from an unmerged commit.

## Follow-up

- Add a server-side main check in galah for uploads/installs that cannot see
  the git repository (deferred; not implemented here).
