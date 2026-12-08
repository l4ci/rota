# Publish and push failures (Steps 10, 11, 11b)

- **Step 10, tag push.** Exit 3 (no origin) or 5 (push failed): stop; the error names the tag SHA for manual recovery. With a `.goreleaser.yaml`, the tag starts the workflow that builds binaries into a draft release.
- **Step 11, publish.** Exits 3 while a draft lacks any of the four `rota_<os>_<arch>` binaries or `checksums.txt`, lacks the `.minisig` of any attached asset (binaries, tarballs, `checksums.txt.minisig`; `install.sh` refuses an unsigned binary, see `docs/contributing/release-signing.md`), or while no release exists and the repo builds with goreleaser, so wait for the workflow (`gh run watch`) and re-run. Pass `--draft` directly when the user requests a draft and the host is GitHub (GitLab refuses it). Exit 4 with `data.blockedBy` `release order` means the release is already published and `--draft` would withdraw it: re-run without `--draft` to update its title and notes, or leave it. Origin on neither host: the verb publishes nothing (`changed: false`) and the summary says `skipped`. Exit 5 (`gh`/`glab` missing): print the error and continue; the tag is already public.
- **Step 11b, branch push.** Exits 3 while the tag is not on origin or its release is missing or still a draft.

## Edge cases

- **Multiple version files:** first match wins; pin with `release.versionFile`.
- **`gh`/`glab` missing but origin matches:** Step 11 fails after the tag push, so the branch is still unpushed. Recovery: install the CLI and re-run `rota release publish <X.Y.Z> --title … --body-file <path> --confirm --confirm-note "<answer>"`; to revert the tag, `git push --delete origin v<X.Y.Z>`.
- **No origin:** push exits 3; publish is skipped. Tag and CHANGELOG stay committed locally.
