#!/bin/sh -eu
## Fails unless the commit of the given tag can be released.

tag=$1
sha=$(git rev-parse "${tag}^{commit}")

fail() {
	echo "::error::$1"
	exit 1
}

git fetch --quiet origin main
git merge-base --is-ancestor "$sha" origin/main ||
	fail "$tag is not on main"

version=$(sed -n '1s/^composectl (\(.*\)) .*/\1/p' debian/changelog)
[ "v$version" = "$tag" ] ||
	fail "debian/changelog is at $version, expected ${tag#v}"

[ -s "release-notes/$tag.md" ] ||
	fail "release-notes/$tag.md is missing"

tests=$(gh run list --workflow ci.yml --commit "$sha" --event push \
	--json conclusion --jq '.[0].conclusion')
[ "$tests" = success ] ||
	fail "tests have not passed on $sha (${tests:-no run})"
