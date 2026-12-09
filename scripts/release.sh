#!/usr/bin/env bash
# Cut a Tordex release: test, tag, build a multi-arch image and push both.
#
#   scripts/release.sh patch          v0.1.0 → v0.1.1
#   scripts/release.sh minor          v0.1.1 → v0.2.0
#   scripts/release.sh major          v0.2.0 → v1.0.0
#   scripts/release.sh v0.3.0         an explicit version
#
# Options:
#   --dry-run      test and build the image only: no tag, no push
#   --skip-tests   don't run lint and tests first
#
# The image goes to $IMAGE:<version> and $IMAGE:latest, for linux/amd64 and
# linux/arm64 (PLATFORMS). IMAGE defaults to ghcr.io/justdr00py/tordex. Log
# in to the registry first, with a token that has write:packages:
#   echo "$TOKEN" | podman login ghcr.io -u <user> --password-stdin
#
# On the server, set in .env:
#   TORDEX_IMAGE=ghcr.io/justdr00py/tordex
#   TORDEX_VERSION=v0.1.0
# then: docker compose pull tordex && docker compose up -d
set -euo pipefail

cd "$(dirname "$0")/.."

IMAGE=${IMAGE:-ghcr.io/justdr00py/tordex}
PLATFORMS=${PLATFORMS:-linux/amd64,linux/arm64}

say() { printf '\033[1m==> %s\033[0m\n' "$*"; }
die() { printf 'release: %s\n' "$*" >&2; exit 1; }

dry=0 tests=1 bump=""
for arg in "$@"; do
	case "$arg" in
	--dry-run) dry=1 ;;
	--skip-tests) tests=0 ;;
	-h | --help) sed -n '2,23p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
	-*) die "unknown option $arg" ;;
	*) [ -z "$bump" ] || die "one version argument only"; bump=$arg ;;
	esac
done
[ -n "$bump" ] || die "usage: scripts/release.sh patch|minor|major|vX.Y.Z [--dry-run] [--skip-tests]"

# 1. The tree must be main, clean and in step with origin.
[ "$(git rev-parse --abbrev-ref HEAD)" = main ] || die "not on main"
[ -z "$(git status --porcelain)" ] || die "the working tree has changes; commit or stash them"
git fetch --tags --quiet origin
[ "$(git rev-parse HEAD)" = "$(git rev-parse origin/main)" ] || die "main differs from origin/main; pull or push first"

# 2. Next version.
last=$(git tag --list 'v[0-9]*.[0-9]*.[0-9]*' --sort=-v:refname | head -n1)
last=${last:-v0.0.0}
IFS=. read -r major minor patch <<<"${last#v}"
case "$bump" in
patch) version="v$major.$minor.$((patch + 1))" ;;
minor) version="v$major.$((minor + 1)).0" ;;
major) version="v$((major + 1)).0.0" ;;
v[0-9]*.[0-9]*.[0-9]*) version=$bump ;;
*) die "bad version $bump (want patch, minor, major or vX.Y.Z)" ;;
esac
[[ "$version" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "bad version $version"
git rev-parse -q --verify "refs/tags/$version" >/dev/null && die "tag $version already exists"
if [ "$last" != v0.0.0 ] && [ "$(git rev-parse "$last^{commit}")" = "$(git rev-parse HEAD)" ]; then
	die "nothing to release: HEAD is already $last"
fi
say "Releasing $version (previous: $last)$([ "$dry" = 1 ] && echo ', dry run')"

# 3. Lint and tests (the same as CI, without the integration tests' DB reset).
if [ "$tests" = 1 ]; then
	say "Lint and tests"
	make lint test
fi

# 4. Multi-arch image, version baked into the binary.
say "Building $IMAGE:$version for $PLATFORMS"
if command -v docker >/dev/null 2>&1 && docker buildx version >/dev/null 2>&1; then
	push_flag=()
	[ "$dry" = 1 ] || push_flag=(--push)
	docker buildx build --platform "$PLATFORMS" --build-arg VERSION="$version" \
		-t "$IMAGE:$version" -t "$IMAGE:latest" "${push_flag[@]}" .
	builder=docker
else
	podman manifest rm "$IMAGE:$version" >/dev/null 2>&1 || true
	podman build --platform "$PLATFORMS" --build-arg VERSION="$version" --manifest "$IMAGE:$version" .
	builder=podman
fi

if [ "$dry" = 1 ]; then
	say "Dry run done: built $IMAGE:$version locally; no tag, no push"
	exit 0
fi

# 5. Push the image first, so a tag never points at a missing image.
if [ "$builder" = podman ]; then
	say "Pushing $IMAGE:$version and :latest"
	podman manifest push --all "$IMAGE:$version" "docker://$IMAGE:$version"
	podman manifest push --all "$IMAGE:$version" "docker://$IMAGE:latest"
fi

# 6. Tag and push the tag.
say "Tagging $version"
notes=$(git log --format='- %s' "${last}..HEAD" 2>/dev/null || git log --format='- %s')
git tag -a "$version" -m "Tordex $version" -m "$notes"
git push --quiet origin "$version"

say "Released $version"
echo "  image: $IMAGE:$version (also :latest)"
echo "  on the server: TORDEX_IMAGE=$IMAGE TORDEX_VERSION=$version in .env, then compose pull tordex && compose up -d"
