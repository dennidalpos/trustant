#!/bin/bash
# Copyright 2025-2026 Nuvolaris Inc
#
# This program is free software: you can redistribute it and/or modify
# it under the terms of the GNU Affero General Public License as published
# by the Free Software Foundation, either version 3 of the License, or
# (at your option) any later version.
#
# This program is distributed in the hope that it will be useful,
# but WITHOUT ANY WARRANTY; without even the implied warranty of
# MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
# GNU Affero General Public License for more details.
#
# You should have received a copy of the GNU Affero General Public License
# along with this program.  If not, see <https://www.gnu.org/licenses/>.

# Publish: push tag, watch CI build (oplugins-truinst is part of this repository)
set -euo pipefail

# Ensure gh is authenticated
if ! gh auth status >/dev/null 2>&1; then
    echo "Error: not logged in to GitHub. Run 'gh auth login' first."
    exit 1
fi

# Get the most recent build tag
TAG=$(git tag -l 'trustant_*' --sort=-creatordate | head -1)
if [ -z "$TAG" ]; then
    echo "Error: no trustant_* tag found. Run './build.sh --tag' first."
    exit 1
fi

# The GitHub repo whose Actions runs are watched: the one the push below goes
# to, so a fork watches its own CI. Prints <owner>/<repo> for https, ssh:// and
# git@host:owner/repo URLs.
origin_repo() {
    local url
    url="$(git remote get-url --push origin)" || return 1
    url="${url%/}"
    url="${url%.git}"
    local form='^((https?|ssh)://[^/]+/|[^/:]+:/?)([^/]+/[^/]+)$'
    [[ "$url" =~ $form ]] || return 1
    echo "${BASH_REMATCH[3]}"
}
# Resolved before anything is pushed.
REPO="${TRUSTANT_PUBLISH_REPO:-$(origin_repo || true)}"
if [ -z "$REPO" ]; then
    echo "Error: cannot read <owner>/<repo> from the origin URL; set TRUSTANT_PUBLISH_REPO."
    exit 1
fi
# CI routes on the tag shape, so publish reports which build the operator is
# about to wait on: a hotfix layer is a couple of minutes, a full image ~20.
HOTFIX=false
if [[ "$TAG" =~ -[0-9]+$ ]]; then
    HOTFIX=true
    echo "Publishing hotfix: $TAG"
else
    echo "Publishing image: $TAG"
fi

# Push the current HEAD to the selected release branch plus the build tag. Not
# --tags: local tags outside the build (vendor/*-baseline) stay local, and a
# stale build tag would start its own CI build.
CURRENT_BRANCH=$(git branch --show-current)
TARGET_BRANCH="${TRUSTANT_PUBLISH_BRANCH:-$CURRENT_BRANCH}"
echo "Pushing HEAD to origin/$TARGET_BRANCH plus tag $TAG..."
git push origin "HEAD:$TARGET_BRANCH" "refs/tags/$TAG"

# Wait for a workflow run matching this tag to appear
echo "Waiting for CI run for tag $TAG..."
for _ in $(seq 1 30); do
    RUN_ID=$(gh run list --repo "$REPO" --limit 5 --json databaseId,headBranch,status \
        --jq ".[] | select(.headBranch==\"$TAG\") | .databaseId" | head -1)
    if [ -n "$RUN_ID" ]; then
        break
    fi
    sleep 2
done

if [ -z "$RUN_ID" ]; then
    echo "Error: no CI run found for tag $TAG after 60s."
    exit 1
fi

echo "Found run $RUN_ID, watching..."
gh run watch "$RUN_ID" --repo "$REPO"

# Check if the run succeeded
STATUS=$(gh run view "$RUN_ID" --repo "$REPO" --json conclusion --jq '.conclusion')
if [ "$STATUS" != "success" ]; then
    echo "Error: CI run failed with status: $STATUS"
    exit 1
fi

# A hotfix never writes oplugins-truinst/opsroot.json, so there is nothing to
# promote here: opsroot still points at the base image.
if $HOTFIX; then
    echo "CI passed. Hotfix image $TAG is in the registry."
    echo
    echo "opsroot.json still points at the base image: a hotfix patches the"
    echo "running StatefulSet and is not a release. To promote it, run"
    echo "./build.sh --build and publish the resulting commit with ./publish.sh."
    echo "Done. Published $TAG successfully."
    exit 0
fi

# oplugins-truinst/ is a normal directory of this repository (formerly a
# release-repository gitlink), so opsroot.json already travelled with the push
# above. There is no separate plugin-repo push.
echo "CI passed. opsroot.json was published with the pushed commit."
echo "Done. Published $TAG successfully."
