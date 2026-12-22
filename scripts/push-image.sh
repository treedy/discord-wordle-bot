#!/bin/sh
# Build and push the discord-wordle-bot container image to a configured registry.
# Tag format defaults to YYYY-MM-DD-<short-git-sha> (UTC) unless overridden.

set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "${SCRIPT_DIR}/.." && pwd)

IMAGE_NAME="discord-wordle-bot"
DOCKERFILE="${REPO_ROOT}/Dockerfile"
CONTEXT_DIR="${REPO_ROOT}"
PLATFORM="${IMAGE_PLATFORM:-linux/amd64}"

REGISTRY_SET=0
REGISTRY_ARG=""
TAG_SET=0
TAG_ARG=""

usage() {
  cat <<EOF
Usage: $0 [options]

Build and push ${IMAGE_NAME} from Dockerfile to a container registry.

Options:
  --registry <registry>    Target container registry or registry/namespace
                           (e.g. ghcr.io/owner, localhost:5001, docker.io/user).
                           Falls back to IMAGE_REGISTRY environment variable.
  --tag <tag>              Override image tag (default: YYYY-MM-DD-<short-git-sha>).
                           Falls back to IMAGE_TAG environment variable.
  --platform <platform>    Target build platform (default: linux/amd64, matching
                           Dockerfile GOARCH=amd64). Falls back to IMAGE_PLATFORM.
  --dockerfile <path>      Path to Dockerfile (default: <repo>/Dockerfile).
  --context <path>         Docker build context directory (default: <repo>).
  -h, --help               Show this help message.
EOF
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --registry)
      if [ "$#" -lt 2 ]; then
        echo "Error: --registry requires a value." >&2
        exit 2
      fi
      REGISTRY_SET=1
      REGISTRY_ARG="$2"
      shift 2
      ;;
    --registry=*)
      REGISTRY_SET=1
      REGISTRY_ARG="${1#--registry=}"
      shift
      ;;
    --tag)
      if [ "$#" -lt 2 ]; then
        echo "Error: --tag requires a value." >&2
        exit 2
      fi
      TAG_SET=1
      TAG_ARG="$2"
      shift 2
      ;;
    --tag=*)
      TAG_SET=1
      TAG_ARG="${1#--tag=}"
      shift
      ;;
    --platform)
      if [ "$#" -lt 2 ]; then
        echo "Error: --platform requires a value." >&2
        exit 2
      fi
      PLATFORM="$2"
      shift 2
      ;;
    --platform=*)
      PLATFORM="${1#--platform=}"
      shift
      ;;
    --dockerfile)
      if [ "$#" -lt 2 ]; then
        echo "Error: --dockerfile requires a value." >&2
        exit 2
      fi
      DOCKERFILE="$2"
      shift 2
      ;;
    --dockerfile=*)
      DOCKERFILE="${1#--dockerfile=}"
      shift
      ;;
    --context)
      if [ "$#" -lt 2 ]; then
        echo "Error: --context requires a value." >&2
        exit 2
      fi
      CONTEXT_DIR="$2"
      shift 2
      ;;
    --context=*)
      CONTEXT_DIR="${1#--context=}"
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "Error: unknown argument '$1'." >&2
      usage >&2
      exit 2
      ;;
  esac
done

trim_whitespace() {
  # Remove leading/trailing spaces and tabs (including mixed sequences).
  val="$1"
  while :; do
    case "$val" in
      " "*|"	"*)
        val="${val#?}"
        ;;
      *)
        break
        ;;
    esac
  done
  while :; do
    case "$val" in
      *" "|*"	")
        val="${val%?}"
        ;;
      *)
        break
        ;;
    esac
  done
  printf '%s' "$val"
}

is_valid_host() {
  (
    LC_ALL=C
    host="$1"
    case "$host" in
      ""|-*|*-|.*|*.|*..*|*[!A-Za-z0-9.-]*)
        exit 1
        ;;
    esac
    old_ifs="$IFS"
    IFS='.'
    set -f
    for label in $host; do
      set +f
      IFS="$old_ifs"
      case "$label" in
        ""|-*|*-)
          exit 1
          ;;
      esac
      IFS='.'
      set -f
    done
    exit 0
  )
}

is_valid_repo_segment() {
  (
    LC_ALL=C
    seg="$1"
    case "$seg" in
      ""|[._-]*|*[._-]|*..*|*___*|*._*|*_.|*.-*|*-.*|*_.*|*_-*|*-_*|*[!a-z0-9._-]*)
        exit 1
        ;;
    esac
    exit 0
  )
}

validate_registry() {
  raw="$1"

  if [ -z "$raw" ]; then
    echo "Error: target container registry is not configured." >&2
    echo "Configure it with a Tiltfile flag or environment variable:" >&2
    echo "  tilt up -- --registry=<registry>" >&2
    echo "  IMAGE_REGISTRY=<registry> tilt up" >&2
    echo "Examples: ghcr.io/<owner>, localhost:5001, docker.io/<username>" >&2
    return 1
  fi

  case "$raw" in
    *://*)
      echo "Error: invalid registry '${raw}': omit URL scheme (use e.g. ghcr.io/owner, not https://ghcr.io/owner)." >&2
      return 1
      ;;
  esac

  # Reject disallowed characters (including whitespace, newlines, shell metacharacters).
  if ! (
    LC_ALL=C
    case "$raw" in
      *[!A-Za-z0-9._:/-]*)
        exit 1
        ;;
    esac
  ); then
    echo "Error: invalid registry '${raw}': contains disallowed characters or whitespace." >&2
    return 1
  fi

  # Normalize trailing slashes before validating path segments.
  reg="$raw"
  while [ "${reg%/}" != "$reg" ]; do
    reg="${reg%/}"
  done

  if [ -z "$reg" ]; then
    echo "Error: invalid registry '${raw}': must not be empty." >&2
    return 1
  fi

  case "$reg" in
    /*|*//*)
      echo "Error: invalid registry '${raw}': must not start with '/' or contain empty path segments." >&2
      return 1
      ;;
  esac

  first="${reg%%/*}"
  first_lower=$(printf '%s' "$first" | LC_ALL=C tr 'A-Z' 'a-z')
  if [ "$first_lower" = "your-registry" ]; then
    echo "Error: invalid registry '${raw}': replace placeholder 'your-registry' with a real container registry." >&2
    return 1
  fi

  case "$first" in
    *:*)
      host="${first%%:*}"
      port="${first#*:}"
      if ! (
        LC_ALL=C
        case "$port" in
          ""|*:*)
            exit 2
            ;;
          *[!0-9]*)
            exit 3
            ;;
        esac
      ); then
        rc=$?
        if [ "$rc" -eq 2 ]; then
          echo "Error: invalid registry '${raw}': invalid host:port segment '${first}'." >&2
        else
          echo "Error: invalid registry '${raw}': port '${port}' must be numeric (1-65535)." >&2
        fi
        return 1
      fi
      if ! is_valid_host "$host"; then
        echo "Error: invalid registry '${raw}': invalid host '${host}'." >&2
        return 1
      fi
      if [ "${#port}" -gt 5 ] || [ "$port" -lt 1 ] || [ "$port" -gt 65535 ]; then
        echo "Error: invalid registry '${raw}': port '${port}' must be between 1 and 65535." >&2
        return 1
      fi
      REGISTRY_HOST="$first"
      ;;
    *.*|localhost)
      if ! is_valid_host "$first"; then
        echo "Error: invalid registry '${raw}': invalid host '${first}'." >&2
        return 1
      fi
      REGISTRY_HOST="$first"
      ;;
    *)
      if ! is_valid_repo_segment "$first"; then
        echo "Error: invalid registry '${raw}': invalid namespace '${first}' (repository namespaces must be lowercase alphanumeric with . _ -)." >&2
        return 1
      fi
      REGISTRY_HOST="docker.io"
      ;;
  esac

  if [ "${reg#*/}" = "$reg" ]; then
    case "$first_lower" in
      docker.io|index.docker.io|registry-1.docker.io)
        echo "Error: invalid registry '${raw}': include a Docker Hub namespace (e.g. docker.io/<username>)." >&2
        return 1
        ;;
    esac
  else
    rest="${reg#*/}"
    old_ifs="$IFS"
    IFS='/'
    # Disable globbing while iterating path segments.
    set -f
    for seg in $rest; do
      set +f
      IFS="$old_ifs"
      case "$seg" in
        *:*)
          echo "Error: invalid registry '${raw}': omit tags from registry (use --tag or IMAGE_TAG instead)." >&2
          return 1
          ;;
      esac
      if ! is_valid_repo_segment "$seg"; then
        echo "Error: invalid registry '${raw}': invalid repository path segment '${seg}' (must be lowercase alphanumeric with . _ -)." >&2
        return 1
      fi
      IFS='/'
      set -f
    done
    set +f
    IFS="$old_ifs"
  fi

  REGISTRY="$reg"
  return 0
}

validate_tag() {
  tag="$1"

  if [ -z "$tag" ]; then
    echo "Error: image tag must not be empty." >&2
    return 1
  fi
  if [ "${#tag}" -gt 128 ]; then
    echo "Error: invalid image tag '${tag}': must be at most 128 characters." >&2
    return 1
  fi
  if ! (
    LC_ALL=C
    case "$tag" in
      [A-Za-z0-9_]*)
        exit 0
        ;;
      *)
        exit 1
        ;;
    esac
  ); then
    echo "Error: invalid image tag '${tag}': must start with an alphanumeric character or '_'." >&2
    return 1
  fi
  if ! (
    LC_ALL=C
    case "$tag" in
      *[!A-Za-z0-9._-]*)
        exit 1
        ;;
    esac
  ); then
    echo "Error: invalid image tag '${tag}': may only contain ASCII letters, digits, '.', '_', and '-'." >&2
    return 1
  fi
  return 0
}

generate_default_tag() {
  date_part=$(date -u +%Y-%m-%d)
  id_part=""
  if command -v git >/dev/null 2>&1; then
    if sha=$(git -C "${CONTEXT_DIR}" rev-parse --short=7 HEAD 2>/dev/null) && [ -n "$sha" ]; then
      id_part="$sha"
    fi
  fi
  if [ -z "$id_part" ]; then
    id_part="$(date -u +%H%M%S)p$$"
  fi
  printf '%s-%s' "$date_part" "$id_part"
}

if [ "$REGISTRY_SET" -eq 1 ]; then
  RAW_REGISTRY=$(trim_whitespace "$REGISTRY_ARG")
else
  RAW_REGISTRY=$(trim_whitespace "${IMAGE_REGISTRY:-}")
fi

REGISTRY=""
REGISTRY_HOST=""
validate_registry "$RAW_REGISTRY"

if [ "$TAG_SET" -eq 1 ]; then
  TAG=$(trim_whitespace "$TAG_ARG")
else
  ENV_TAG=$(trim_whitespace "${IMAGE_TAG:-}")
  if [ -n "$ENV_TAG" ]; then
    TAG="$ENV_TAG"
  else
    TAG=$(generate_default_tag)
  fi
fi

validate_tag "$TAG"

PLATFORM=$(trim_whitespace "$PLATFORM")

if ! command -v docker >/dev/null 2>&1; then
  echo "Error: 'docker' CLI not found in PATH." >&2
  exit 1
fi

if [ ! -f "$DOCKERFILE" ]; then
  echo "Error: Dockerfile not found at '${DOCKERFILE}'." >&2
  exit 1
fi

if command -v git >/dev/null 2>&1; then
  if git -C "${CONTEXT_DIR}" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    if [ -n "$(git -C "${CONTEXT_DIR}" status --porcelain 2>/dev/null || true)" ]; then
      echo "Warning: git working tree has uncommitted changes; building from current workspace." >&2
    fi
  fi
fi

IMAGE_REF="${REGISTRY}/${IMAGE_NAME}:${TAG}"

echo "Building ${IMAGE_REF}..."
if [ -n "$PLATFORM" ]; then
  set -- docker build --platform "${PLATFORM}" -f "${DOCKERFILE}" -t "${IMAGE_REF}" "${CONTEXT_DIR}"
else
  set -- docker build -f "${DOCKERFILE}" -t "${IMAGE_REF}" "${CONTEXT_DIR}"
fi
if ! "$@"; then
  echo "Error: docker build failed for ${IMAGE_REF}." >&2
  exit 1
fi

echo "Pushing ${IMAGE_REF}..."
if ! docker push "${IMAGE_REF}"; then
  echo "Error: docker push failed for ${IMAGE_REF}." >&2
  case "$REGISTRY_HOST" in
    docker.io|index.docker.io|registry-1.docker.io)
      echo "Check that you are authenticated to Docker Hub ('docker login') and that the repository is reachable." >&2
      ;;
    *)
      echo "Check that you are authenticated to '${REGISTRY_HOST}' ('docker login ${REGISTRY_HOST}') and that the registry is reachable." >&2
      ;;
  esac
  exit 1
fi

echo "Pushed image: ${IMAGE_REF}"
