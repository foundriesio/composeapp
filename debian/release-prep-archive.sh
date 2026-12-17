#!/bin/sh -e
## Used to download and prepare a composectl release for publishing. It:
##  * rsyncs current package archive contents locally
##  * copies the .debs built by the release workflow into local archive
## Things will be formatted for the release-publish-archive.sh script to process

if [ $# -ne 2 ] ; then
	echo "Usage: $0 <package-repo-dir> <version>"
	echo "  example: $0 bin/package-repo-dir 1.1.0"
	exit 0
fi

releasedir=$1
version=$2
version=${version#v} # make sure its 0.1.0 not v0.1.0

gsutil -m rsync -r gs://fioup.foundries.io/ ${releasedir}/

# A release has no attached files: the .debs are artifacts of its workflow run.
repo=foundriesio/composeapp
run=$(gh run list -R $repo --workflow release.yml --branch "v${version}" \
	--status success --limit 1 --json databaseId --jq '.[0].databaseId')
if [ -z "$run" ] ; then
	echo "No successful release run found for v${version}"
	exit 1
fi
for arch in amd64 arm64 ; do
	deb=composectl_${version}_${arch}.deb
	rm -f ${releasedir}/pkg/deb/pool/${deb}
	gh run download $run -R $repo -n ${deb} -D ${releasedir}/pkg/deb/pool/
done
