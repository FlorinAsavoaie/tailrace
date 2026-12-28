---
name: release
description: Release what is on main as a new version of tailrace.
argument-hint: v1.2.3 or v1.2.3-rc.1
disable-model-invocation: true
---

# Release tailrace

Version to release: $ARGUMENTS

A release can't be undone: neither it nor its tag can be changed afterwards, and
nothing can be added to it. A bad one is only fixed by a new version. Never create the
tag or the release by hand, the workflow creates both.

1. Run `git fetch --tags origin`, and look at the existing tags and at what is on
   `origin/main` since the last one. If no version was given, suggest one and ask.
   It has the form `v1.2.3`. With a hyphen, such as `v1.2.3-rc.1`, it becomes a
   prerelease.
2. Check that CI passed for the head of `origin/main`. Only what is there gets
   released, so point out local commits that aren't.
3. Tell the user the version, whether it is a prerelease, and the commits in it. Wait
   for their confirmation.
4. Start the workflow:

   ```sh
   gh workflow run release.yml --ref main -f version=<version>
   ```

5. Find its run with `gh run list --workflow release.yml` and follow it with
   `gh run watch <id> --exit-status`. If it waits for an approval of the `release`
   environment, leave that to the user.
6. It ends by starting `repository.yml`, which adds the release to the package
   repository. Check that this run succeeds too. If it doesn't, it can be started
   again with `gh workflow run repository.yml --ref main`.
7. Report the link to the release. If something failed, say what, and whether the
   release exists already: if it does, its version can't be used again.
