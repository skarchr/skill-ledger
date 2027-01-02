# Contributing

Thanks for helping improve Skill Ledger. Bug reports, fixes, and small improvements are welcome. For larger changes, please open an issue first so we can agree on the approach before you spend time on it.

## Build and test

You need Go 1.26 or newer, and Git 2.39 or newer for the Git-backed tests.

```sh
go build -o skle ./cmd/skle
go test ./...
go vet ./...
```

Please make sure tests and vet pass before opening a pull request, and add or update tests for behavior you change. Keep pull requests focused on one change.

## Releasing (maintainers)

Releases are cut by pushing a version tag. The GitHub Actions workflow then runs the tests, builds archives for macOS and Linux on amd64 and arm64, and creates a GitHub release with the archives and a `checksums.txt` attached. Finally, it updates the `skle` formula in [skarchr/homebrew-tap](https://github.com/skarchr/homebrew-tap) to the new version. Prerelease tags such as `v0.2.0-rc1` skip the Homebrew update.

1. Make sure `main` is green and contains everything for the release.
2. Optionally check the build locally: `make release VERSION=vX.Y.Z` writes the archives to `dist/`.
3. Tag and push:

   ```sh
   git tag vX.Y.Z
   git push origin vX.Y.Z
   ```

4. Check the workflow run in the Actions tab, the new release page, and the new commit in the tap.

The `update-homebrew` job pushes to the tap with a deploy key: the public key has write access on `homebrew-tap`, and the private key is the `HOMEBREW_TAP_DEPLOY_KEY` Actions secret in this repository. If only that job fails, the release itself is fine; fix the cause and re-run the failed job.

Versions follow [semantic versioning](https://semver.org) and stay at `v0.x` while the tool is still changing. Moving to `v2` or later would require the module path to end in `/v2`.

Published tags are permanent. Go's module proxy keeps the first copy of a tag it sees, so never move or delete a pushed tag; fix a bad release by tagging a new version.
