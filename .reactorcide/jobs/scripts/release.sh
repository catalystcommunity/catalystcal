#!/usr/bin/env bash
# Release on merge to main:
#   1. semver-tags reads the conventional commits since the last v* tag,
#      calculates the bump. The atomic Git push creates the vX.Y.Z tag on
#      the tested merge commit. The tag starts the
#      catalystcal-release workflow, which builds and pushes the images.
#   2. Write the version to version/VERSION.txt and helm_chart/Chart.yaml,
#      regenerate the client packages (each manifest carries the version),
#      commit, and push to main. Tag the bump commit clients/go/vX.Y.Z, so
#      `go get github.com/catalystcommunity/catalystcal/clients/go@vX.Y.Z`
#      resolves.
#   3. Package the Helm chart and attach it to a GitHub release.
#
# SKIP_GITHUB=true (automatic under `reactorcide run-local`) skips every push
# and the GitHub release, so the flow can run against a working tree.
source "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
cd "$SRC_DIR"

SEMVER_TAGS_VERSION="v0.4.0"
GHCLI_VERSION="2.63.2"
REPO_SLUG="${REACTORCIDE_REPO:-catalystcommunity/catalystcal}"

if [ "${REACTORCIDE_WORKER_MODE:-remote}" = "local" ] && [ -z "${SKIP_GITHUB:-}" ]; then
    log "run-local detected: SKIP_GITHUB=true"
    SKIP_GITHUB=true
fi
SKIP_GITHUB="${SKIP_GITHUB:-false}"

if [ "$SKIP_GITHUB" != "true" ]; then
    [ -n "${GITHUB_PAT:-}" ] || die "GITHUB_PAT is not set"
    source "$(dirname "${BASH_SOURCE[0]}")/release-git.sh"
    prepare_release_git
fi

log "Install semver-tags ${SEMVER_TAGS_VERSION}"
curl -fsSL "https://github.com/catalystcommunity/semver-tags/releases/download/${SEMVER_TAGS_VERSION}/semver-tags.tar.gz" \
    -o /tmp/semver-tags.tar.gz
tar -xzf /tmp/semver-tags.tar.gz -C "$LOCAL_BIN"
chmod +x "$LOCAL_BIN/semver-tags"

if [ -n "${existing_tag:-}" ]; then
    new_tag=$existing_tag
else
    semver-tags run --dry_run --output_json > /tmp/semver-output.txt
    new_tag=$(python3 - /tmp/semver-output.txt <<'END_PLAN'
import json
import re
import sys
from pathlib import Path

lines = Path(sys.argv[1]).read_text().splitlines()
plan = json.loads(lines[-1])
if plan["New_release_published"] == "true":
    tag = plan["New_release_git_tag"]
    if not re.fullmatch(r"v[0-9]+\.[0-9]+\.[0-9]+", tag):
        raise SystemExit("Unexpected release tag")
    print(tag)
END_PLAN
)
fi
if [ -z "$new_tag" ]; then
    echo "No new release needed."
    exit 0
fi
version="${new_tag#v}"
log "New release: ${new_tag}"

log "Write version ${version}"
echo "$version" > version/VERSION.txt
sed -i "s/^version: .*/version: ${version}/" helm_chart/Chart.yaml
sed -i "s/^appVersion: .*/appVersion: \"${version}\"/" helm_chart/Chart.yaml

log "Stamp the client packages with ${version}"
setup_go
scratch="$(mktemp -d /tmp/csilgen.XXXXXX)"
real_home="$HOME"
install_csilgen "$scratch"
bash csil/regenerate.sh
export HOME="$real_home"
rm -rf "$scratch"

if [ "$SKIP_GITHUB" != "true" ] && [ -z "${existing_tag:-}" ]; then
    git add version/VERSION.txt helm_chart/Chart.yaml api/internal/csil clients
    if git diff --cached --quiet; then
        echo "No version changes to commit"
    else
        git commit -m "ci: bump version to ${version}"
    fi
    go_tag="clients/go/v${version}"
    git push --atomic origin HEAD:refs/heads/main \
        "$REACTORCIDE_SHA:refs/tags/$new_tag" "HEAD:refs/tags/$go_tag"
    log "Tagged ${go_tag}"
fi

install_helm
release_dir="/tmp/release"
rm -rf "$release_dir"
mkdir -p "$release_dir"
helm package helm_chart --destination "$release_dir"
ls -l "$release_dir"

if [ "$SKIP_GITHUB" = "true" ]; then
    log "SKIP_GITHUB=true: no GitHub release. Chart left in ${release_dir}"
    exit 0
fi

log "Create GitHub release ${new_tag}"
curl -fsSL "https://github.com/cli/cli/releases/download/v${GHCLI_VERSION}/gh_${GHCLI_VERSION}_linux_amd64.tar.gz" -o /tmp/gh.tar.gz
tar -xzf /tmp/gh.tar.gz -C /tmp
wait_for_github_tag "$new_tag"
export PATH="/tmp/gh_${GHCLI_VERSION}_linux_amd64/bin:$PATH"
GH_TOKEN="$GITHUB_PAT" publish_github_assets "$new_tag" "$release_dir"/*.tgz
log "Released ${new_tag}"
