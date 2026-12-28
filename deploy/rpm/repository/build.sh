#!/usr/bin/env bash
# Writes dnf repositories of all releases on GitHub to a directory: one with the
# releases and one with the prereleases for each distribution that has a .repo file
# here. They only refer to the packages, which stay on GitHub.
#
# Usage: GH_REPO=owner/name build.sh <URL of the directory> <directory>
#
# Needs gh and createrepo_c.
set -euo pipefail

url=${1%/}
out=$2
here=$(cd "$(dirname "$0")" && pwd)
packages=$(mktemp -d)
trap 'rm -rf "$packages"' EXIT

# A failure to list them must not look like there are none.
assets=$(gh api --paginate "repos/$GH_REPO/releases?per_page=100" --jq '
  .[] | select(.draft | not) | . as $release | .assets[] | select(.name | endswith(".rpm"))
  | [$release.tag_name, (if $release.prerelease then "rc" else "stable" end), .name] | @tsv')

for file in "$here"/*.repo; do
  distro=$(basename "$file" .repo)
  for channel in stable rc; do
    dir=$packages/$distro/$channel
    mkdir -p "$dir" "$out/$distro/$channel"
    while IFS=$'\t' read -r tag asset_channel asset; do
      if [[ $asset_channel == "$channel" && $asset == tailrace."$distro".*.rpm ]]; then
        gh release download "$tag" --repo "$GH_REPO" --pattern "$asset" --dir "$dir/$tag"
      fi
    done <<<"$assets"
    # The directories are named like those on GitHub, so the paths fit there too.
    # Not every dnf can read newer compression formats.
    createrepo_c --quiet --general-compress-type=gz --outputdir "$out/$distro/$channel" \
      --baseurl "${GITHUB_SERVER_URL:-https://github.com}/$GH_REPO/releases/download/" "$dir"
  done
  sed "s|@URL@|$url|" "$file" >"$out/$distro/tailrace.repo"
done
