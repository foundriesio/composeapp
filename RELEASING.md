# RELEASING

A GitHub Release contains the source code and the release notes only: no binaries are attached to it.
The Debian `.deb` packages (amd64, arm64) are published to the package archive.

A release is created automatically by GitHub Actions when a tag matching `v*` is pushed.

The semantic versioning is applied, i.e. it follows SemVer `(vMAJOR.MINOR.PATCH)` format.

---

## Release Steps

### 1) Create a branch for the release changelog

```bash
git checkout main
git pull
git checkout -b changelog/1.1.0
```

### Update debian/changelog

```bash
make release-prep VERSION=1.1.0 # version without "v" prefix
```

The new entry is marked as released to `unstable`. If needed, edit debian/changelog manually.

### Write the release notes

Add `release-notes/v1.1.0.md`; it becomes the text of the GitHub Release.
Start with what the release means for a user, followed by a numbered list of the key changes.
Then add the sections that apply: `New features`, `Bug fixes`, `Changes`, `Upgrade notes`.
See the previous releases in `release-notes/` for an example.

### Build and test locally

```bash
make deb
make deb-lint
make deb-test
```

### Commit And Open a PR

```bash
git add debian/changelog release-notes/v1.1.0.md
git commit -m "debian: release 1.1.0"
git push -u origin changelog/v1.1.0
```

Open a PR and merge it into main after review and approval.

### Tag Release

After the PR is merged:

```bash
git checkout main
git pull
git tag v1.1.0
git push origin v1.1.0
```

This triggers GitHub Actions to build the binaries and the Debian packages, and to create the GitHub Release.
The workflow refuses a tag that is not on main, that does not match the version in `debian/changelog`,
that has no release notes, or whose commit has not passed the tests.

The packages are kept as artifacts of the workflow run for 90 days, so publish them to the archive within that time.

### Publish Debian Packages to Archive

Assume we are releasing v1.1.0. The first script needs `gh` and `gsutil`, both logged in;
it takes the packages from the workflow run of the tag.

```
 mkdir /tmp/archive
 ./debian/release-prep-archive.sh /tmp/archive 1.1.0
 ./debian/release-publish-archive.sh <full path to signing keys>/ /tmp/archive
```

The second script signs the archive and then checks it against the published one: it fails if a published
package would be dropped or changed, and prints the packages added and the files the upload will send.
Read that output, then push to the archive: the packages first, then the indexes.

```
 gsutil -m rsync -r -x 'pkg/deb/dists/.*' /tmp/archive/ gs://fioup.foundries.io/
 gsutil -m -h 'Cache-Control:no-cache, max-age=0' rsync -r /tmp/archive/pkg/deb/dists/ gs://fioup.foundries.io/pkg/deb/dists/
```

The indexes must not be cached. Served from a cache they change one by one over an hour,
and `apt-get update` fails meanwhile because `InRelease` and `Packages` do not match.
