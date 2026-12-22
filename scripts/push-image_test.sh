#!/bin/sh
# Unit/integration tests for scripts/push-image.sh using stubbed docker/git binaries.

set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "${SCRIPT_DIR}/.." && pwd)
PUSH_SCRIPT="${SCRIPT_DIR}/push-image.sh"

TMP_DIR=$(mktemp -d)
trap 'rm -rf "${TMP_DIR}"' EXIT

STUB_BIN="${TMP_DIR}/bin"
mkdir -p "${STUB_BIN}"

DOCKER_LOG="${TMP_DIR}/docker.log"
GIT_SHA_FILE="${TMP_DIR}/git_sha"
GIT_DIRTY_FILE="${TMP_DIR}/git_dirty"
DOCKER_BUILD_FAIL_FILE="${TMP_DIR}/docker_build_fail"
DOCKER_PUSH_FAIL_FILE="${TMP_DIR}/docker_push_fail"

cat > "${STUB_BIN}/docker" <<EOF
#!/bin/sh
set -eu
printf '%s\n' "\$*" >> "${DOCKER_LOG}"
case "\${1:-}" in
  build)
    if [ -f "${DOCKER_BUILD_FAIL_FILE}" ]; then
      echo "stub docker build error" >&2
      exit 1
    fi
    exit 0
    ;;
  push)
    if [ -f "${DOCKER_PUSH_FAIL_FILE}" ]; then
      echo "unauthorized: authentication required" >&2
      exit 1
    fi
    exit 0
    ;;
  *)
    echo "unexpected docker command: \$*" >&2
    exit 1
    ;;
esac
EOF
chmod +x "${STUB_BIN}/docker"

cat > "${STUB_BIN}/git" <<EOF
#!/bin/sh
set -eu
# Accept optional -C <dir>
if [ "\${1:-}" = "-C" ]; then
  shift 2
fi
case "\${1:-}" in
  rev-parse)
    if [ "\${2:-}" = "--is-inside-work-tree" ]; then
      [ -f "${GIT_SHA_FILE}" ] && echo "true" && exit 0
      exit 128
    fi
    if [ -f "${GIT_SHA_FILE}" ]; then
      cat "${GIT_SHA_FILE}"
      exit 0
    fi
    exit 128
    ;;
  status)
    if [ -f "${GIT_DIRTY_FILE}" ]; then
      echo " M main.go"
    fi
    exit 0
    ;;
  *)
    exit 0
    ;;
esac
EOF
chmod +x "${STUB_BIN}/git"

PASS_COUNT=0
FAIL_COUNT=0
LAST_OUT=""
LAST_RC=0

reset_stubs() {
  rm -f "${DOCKER_LOG}" "${GIT_SHA_FILE}" "${GIT_DIRTY_FILE}" "${DOCKER_BUILD_FAIL_FILE}" "${DOCKER_PUSH_FAIL_FILE}"
  echo "a1b2c3d" > "${GIT_SHA_FILE}"
}

assert_contains() {
  haystack="$1"
  needle="$2"
  label="$3"
  case "$haystack" in
    *"$needle"*)
      return 0
      ;;
    *)
      echo "FAIL [${label}]: expected output to contain '${needle}'" >&2
      echo "  actual output:" >&2
      printf '%s\n' "$haystack" >&2
      FAIL_COUNT=$((FAIL_COUNT + 1))
      return 1
      ;;
  esac
}

run_cmd() {
  set +e
  LAST_OUT=$("$@" 2>&1)
  LAST_RC=$?
  set -e
}

run_expect_fail() {
  label="$1"
  expected_msg="$2"
  shift 2
  reset_stubs
  run_cmd env -u IMAGE_REGISTRY -u IMAGE_TAG -u IMAGE_PLATFORM PATH="${STUB_BIN}:${PATH}" "$@"
  if [ "$LAST_RC" -eq 0 ]; then
    echo "FAIL [${label}]: expected non-zero exit code, got 0" >&2
    echo "  output: ${LAST_OUT}" >&2
    FAIL_COUNT=$((FAIL_COUNT + 1))
    return
  fi
  if assert_contains "$LAST_OUT" "$expected_msg" "$label"; then
    PASS_COUNT=$((PASS_COUNT + 1))
  fi
}

run_expect_ok() {
  label="$1"
  shift
  run_cmd "$@"
  if [ "$LAST_RC" -ne 0 ]; then
    echo "FAIL [${label}]: expected exit code 0, got ${LAST_RC}" >&2
    echo "  output: ${LAST_OUT}" >&2
    FAIL_COUNT=$((FAIL_COUNT + 1))
    return 1
  fi
  return 0
}

TODAY_UTC=$(date -u +%Y-%m-%d)

# 1. Missing registry
run_expect_fail "missing-registry" "target container registry is not configured" "${PUSH_SCRIPT}"

# 2. Explicit empty --registry overrides IMAGE_REGISTRY
reset_stubs
run_cmd env PATH="${STUB_BIN}:${PATH}" IMAGE_REGISTRY="ghcr.io/owner" "${PUSH_SCRIPT}" --registry=""
if [ "$LAST_RC" -eq 0 ]; then
  echo "FAIL [explicit-empty-registry]: expected non-zero exit code, got 0" >&2
  FAIL_COUNT=$((FAIL_COUNT + 1))
elif assert_contains "$LAST_OUT" "target container registry is not configured" "explicit-empty-registry"; then
  PASS_COUNT=$((PASS_COUNT + 1))
fi

# 3. Placeholder registries
run_expect_fail "placeholder-registry" "placeholder 'your-registry'" "${PUSH_SCRIPT}" --registry your-registry
run_expect_fail "placeholder-registry-subpath" "placeholder 'your-registry'" "${PUSH_SCRIPT}" --registry your-registry/team

# 4. Invalid registries
run_expect_fail "registry-with-scheme" "omit URL scheme" "${PUSH_SCRIPT}" --registry https://ghcr.io/owner
run_expect_fail "registry-uppercase-path" "must be lowercase" "${PUSH_SCRIPT}" --registry ghcr.io/MyOrg
run_expect_fail "registry-empty-segment" "empty path segments" "${PUSH_SCRIPT}" --registry ghcr.io//owner
run_expect_fail "registry-leading-slash" "must not start with '/'" "${PUSH_SCRIPT}" --registry /ghcr.io/owner
run_expect_fail "registry-with-tag" "omit tags from registry" "${PUSH_SCRIPT}" --registry ghcr.io/owner:latest
run_expect_fail "registry-nonnumeric-port" "must be numeric" "${PUSH_SCRIPT}" --registry ghcr.io:abc/owner
run_expect_fail "registry-port-out-of-range" "between 1 and 65535" "${PUSH_SCRIPT}" --registry ghcr.io:70000/owner
run_expect_fail "registry-port-zero" "between 1 and 65535" "${PUSH_SCRIPT}" --registry ghcr.io:0/owner
run_expect_fail "registry-shell-chars" "disallowed characters" "${PUSH_SCRIPT}" --registry "ghcr.io/owner; echo pwned"
run_expect_fail "registry-only-slashes" "must not be empty" "${PUSH_SCRIPT}" --registry "///"
run_expect_fail "registry-bare-docker-io" "include a Docker Hub namespace" "${PUSH_SCRIPT}" --registry docker.io
run_expect_fail "registry-bad-host-label" "invalid host" "${PUSH_SCRIPT}" --registry foo-.bar/owner
run_expect_fail "registry-bad-segment-sep" "invalid repository path segment" "${PUSH_SCRIPT}" --registry ghcr.io/a._b
run_expect_fail "registry-triple-underscore" "invalid repository path segment" "${PUSH_SCRIPT}" --registry ghcr.io/a___b

# 5. Invalid tags
run_expect_fail "empty-explicit-tag" "image tag must not be empty" "${PUSH_SCRIPT}" --registry ghcr.io/owner --tag=""
run_expect_fail "tag-leading-hyphen" "must start with an alphanumeric" "${PUSH_SCRIPT}" --registry ghcr.io/owner --tag=-bad
run_expect_fail "tag-leading-dot" "must start with an alphanumeric" "${PUSH_SCRIPT}" --registry ghcr.io/owner --tag=.bad
run_expect_fail "tag-with-colon" "may only contain" "${PUSH_SCRIPT}" --registry ghcr.io/owner --tag=bad:tag
run_expect_fail "tag-with-slash" "may only contain" "${PUSH_SCRIPT}" --registry ghcr.io/owner --tag=bad/tag
run_expect_fail "tag-with-space" "may only contain" "${PUSH_SCRIPT}" --registry ghcr.io/owner --tag="bad tag"
LONG_TAG=$(awk 'BEGIN { for (i = 0; i < 129; i++) printf "a" }')
run_expect_fail "tag-too-long" "at most 128 characters" "${PUSH_SCRIPT}" --registry ghcr.io/owner --tag="${LONG_TAG}"

# 6. Happy path: default dynamic YYYY-MM-DD-<short-sha> tag and linux/amd64 platform
reset_stubs
expected_ref="ghcr.io/owner/discord-wordle-bot:${TODAY_UTC}-a1b2c3d"
if run_expect_ok "happy-default" env -u IMAGE_REGISTRY -u IMAGE_TAG -u IMAGE_PLATFORM PATH="${STUB_BIN}:${PATH}" "${PUSH_SCRIPT}" --registry ghcr.io/owner; then
  docker_calls=$(cat "${DOCKER_LOG}")
  if assert_contains "$LAST_OUT" "Pushed image: ${expected_ref}" "happy-default-output" \
    && assert_contains "$docker_calls" "build --platform linux/amd64 -f ${REPO_ROOT}/Dockerfile -t ${expected_ref} ${REPO_ROOT}" "happy-default-build" \
    && assert_contains "$docker_calls" "push ${expected_ref}" "happy-default-push"; then
    PASS_COUNT=$((PASS_COUNT + 1))
  fi
fi

# 7. Dynamic tag updates when git HEAD changes
reset_stubs
echo "9f8e7d6" > "${GIT_SHA_FILE}"
expected_ref2="ghcr.io/owner/discord-wordle-bot:${TODAY_UTC}-9f8e7d6"
if run_expect_ok "dynamic-git-sha" env -u IMAGE_REGISTRY -u IMAGE_TAG -u IMAGE_PLATFORM PATH="${STUB_BIN}:${PATH}" "${PUSH_SCRIPT}" --registry ghcr.io/owner; then
  if assert_contains "$LAST_OUT" "Pushed image: ${expected_ref2}" "dynamic-git-sha"; then
    PASS_COUNT=$((PASS_COUNT + 1))
  fi
fi

# 8. Fallback unique tag when git fails / unavailable
reset_stubs
rm -f "${GIT_SHA_FILE}"
if run_expect_ok "git-unavailable-fallback" env -u IMAGE_REGISTRY -u IMAGE_TAG -u IMAGE_PLATFORM PATH="${STUB_BIN}:${PATH}" "${PUSH_SCRIPT}" --registry localhost:5001; then
  if printf '%s\n' "$LAST_OUT" | grep -Eq "^Pushed image: localhost:5001/discord-wordle-bot:${TODAY_UTC}-[0-9]{6}p[0-9]+$"; then
    PASS_COUNT=$((PASS_COUNT + 1))
  else
    echo "FAIL [git-unavailable-fallback]: unexpected output: ${LAST_OUT}" >&2
    FAIL_COUNT=$((FAIL_COUNT + 1))
  fi
fi

# 9. Env var fallback (IMAGE_REGISTRY + IMAGE_TAG)
reset_stubs
expected_env_ref="localhost:5001/discord-wordle-bot:2026-12-22-01"
if run_expect_ok "env-fallback" env PATH="${STUB_BIN}:${PATH}" IMAGE_REGISTRY="localhost:5001" IMAGE_TAG="2026-12-22-01" "${PUSH_SCRIPT}"; then
  if assert_contains "$LAST_OUT" "Pushed image: ${expected_env_ref}" "env-fallback"; then
    PASS_COUNT=$((PASS_COUNT + 1))
  fi
fi

# 10. Whitespace-only IMAGE_TAG falls back to dynamic default tag; mixed whitespace trimmed
reset_stubs
expected_ws_ref="ghcr.io/owner/discord-wordle-bot:${TODAY_UTC}-a1b2c3d"
if run_expect_ok "whitespace-env-tag" env PATH="${STUB_BIN}:${PATH}" IMAGE_REGISTRY=" 	 ghcr.io/owner 	 " IMAGE_TAG=" 	 " "${PUSH_SCRIPT}"; then
  if assert_contains "$LAST_OUT" "Pushed image: ${expected_ws_ref}" "whitespace-env-tag"; then
    PASS_COUNT=$((PASS_COUNT + 1))
  fi
fi

# 11. CLI flags override env vars, --registry= form, multi-segment registry & trailing slash normalization
reset_stubs
expected_override_ref="us-docker.pkg.dev/my-proj/my-repo/discord-wordle-bot:2026-12-22-rc1"
if run_expect_ok "cli-override-multi-segment" env PATH="${STUB_BIN}:${PATH}" IMAGE_REGISTRY="old.example.com" IMAGE_TAG="old-tag" \
  "${PUSH_SCRIPT}" --registry="us-docker.pkg.dev/my-proj/my-repo///" --tag="2026-12-22-rc1"; then
  if assert_contains "$LAST_OUT" "Pushed image: ${expected_override_ref}" "cli-override-multi-segment"; then
    PASS_COUNT=$((PASS_COUNT + 1))
  fi
fi

# 12. localhost:port/namespace works
reset_stubs
expected_local_ns="localhost:5000/team/discord-wordle-bot:${TODAY_UTC}-a1b2c3d"
if run_expect_ok "localhost-port-ns" env -u IMAGE_REGISTRY -u IMAGE_TAG -u IMAGE_PLATFORM PATH="${STUB_BIN}:${PATH}" "${PUSH_SCRIPT}" --registry localhost:5000/team; then
  if assert_contains "$LAST_OUT" "Pushed image: ${expected_local_ns}" "localhost-port-ns"; then
    PASS_COUNT=$((PASS_COUNT + 1))
  fi
fi

# 13. Docker Hub single-segment namespace
reset_stubs
expected_hub_ref="myuser/discord-wordle-bot:${TODAY_UTC}-a1b2c3d"
if run_expect_ok "dockerhub-namespace" env -u IMAGE_REGISTRY -u IMAGE_TAG -u IMAGE_PLATFORM PATH="${STUB_BIN}:${PATH}" "${PUSH_SCRIPT}" --registry myuser; then
  if assert_contains "$LAST_OUT" "Pushed image: ${expected_hub_ref}" "dockerhub-namespace"; then
    PASS_COUNT=$((PASS_COUNT + 1))
  fi
fi

# 14. Custom --platform, --dockerfile, and --context flags
reset_stubs
CUSTOM_CTX="${TMP_DIR}/ctx"
mkdir -p "${CUSTOM_CTX}"
touch "${CUSTOM_CTX}/Dockerfile.custom"
expected_custom_ref="ghcr.io/owner/discord-wordle-bot:2026-12-22-custom"
if run_expect_ok "custom-flags" env -u IMAGE_REGISTRY -u IMAGE_TAG -u IMAGE_PLATFORM PATH="${STUB_BIN}:${PATH}" \
  "${PUSH_SCRIPT}" --registry ghcr.io/owner --tag 2026-12-22-custom \
  --platform linux/arm64 --dockerfile "${CUSTOM_CTX}/Dockerfile.custom" --context "${CUSTOM_CTX}"; then
  docker_calls=$(cat "${DOCKER_LOG}")
  if assert_contains "$docker_calls" "build --platform linux/arm64 -f ${CUSTOM_CTX}/Dockerfile.custom -t ${expected_custom_ref} ${CUSTOM_CTX}" "custom-flags-build"; then
    PASS_COUNT=$((PASS_COUNT + 1))
  fi
fi

# 15. Missing Dockerfile fails clearly
run_expect_fail "missing-dockerfile" "Dockerfile not found" "${PUSH_SCRIPT}" --registry ghcr.io/owner --dockerfile "${TMP_DIR}/NoSuchDockerfile"

# 16. Docker build failure stops before push
reset_stubs
touch "${DOCKER_BUILD_FAIL_FILE}"
run_cmd env -u IMAGE_REGISTRY -u IMAGE_TAG -u IMAGE_PLATFORM PATH="${STUB_BIN}:${PATH}" "${PUSH_SCRIPT}" --registry ghcr.io/owner
docker_calls=$(cat "${DOCKER_LOG}")
case "$docker_calls" in
  *"push "*)
    echo "FAIL [build-fail-no-push]: docker push should not run after build failure" >&2
    FAIL_COUNT=$((FAIL_COUNT + 1))
    ;;
  *)
    if [ "$LAST_RC" -eq 0 ]; then
      echo "FAIL [build-fail-msg]: expected non-zero exit code" >&2
      FAIL_COUNT=$((FAIL_COUNT + 1))
    elif assert_contains "$LAST_OUT" "docker build failed" "build-fail-msg"; then
      PASS_COUNT=$((PASS_COUNT + 1))
    fi
    ;;
esac

# 17. Docker push failure (auth error) prints actionable login hint for custom registry
reset_stubs
touch "${DOCKER_PUSH_FAIL_FILE}"
run_cmd env -u IMAGE_REGISTRY -u IMAGE_TAG -u IMAGE_PLATFORM PATH="${STUB_BIN}:${PATH}" "${PUSH_SCRIPT}" --registry ghcr.io/owner
if [ "$LAST_RC" -eq 0 ]; then
  echo "FAIL [push-fail-ghcr]: expected non-zero exit code" >&2
  FAIL_COUNT=$((FAIL_COUNT + 1))
elif assert_contains "$LAST_OUT" "docker push failed" "push-fail-msg" \
  && assert_contains "$LAST_OUT" "docker login ghcr.io" "push-fail-login-hint"; then
  PASS_COUNT=$((PASS_COUNT + 1))
fi

# 18. Docker push failure for Docker Hub prints 'docker login' hint
reset_stubs
touch "${DOCKER_PUSH_FAIL_FILE}"
run_cmd env -u IMAGE_REGISTRY -u IMAGE_TAG -u IMAGE_PLATFORM PATH="${STUB_BIN}:${PATH}" "${PUSH_SCRIPT}" --registry myuser
if [ "$LAST_RC" -eq 0 ]; then
  echo "FAIL [push-fail-dockerhub]: expected non-zero exit code" >&2
  FAIL_COUNT=$((FAIL_COUNT + 1))
elif assert_contains "$LAST_OUT" "docker login" "push-fail-dockerhub-hint" \
  && assert_contains "$LAST_OUT" "Docker Hub" "push-fail-dockerhub-label"; then
  PASS_COUNT=$((PASS_COUNT + 1))
fi

# 19. Dirty git working tree prints warning but still succeeds
reset_stubs
touch "${GIT_DIRTY_FILE}"
if run_expect_ok "dirty-warning" env -u IMAGE_REGISTRY -u IMAGE_TAG -u IMAGE_PLATFORM PATH="${STUB_BIN}:${PATH}" "${PUSH_SCRIPT}" --registry ghcr.io/owner; then
  if assert_contains "$LAST_OUT" "Warning: git working tree has uncommitted changes" "dirty-warning" \
    && assert_contains "$LAST_OUT" "Pushed image: ghcr.io/owner/discord-wordle-bot:${TODAY_UTC}-a1b2c3d" "dirty-still-pushes"; then
    PASS_COUNT=$((PASS_COUNT + 1))
  fi
fi

# 20. Missing docker CLI
reset_stubs
NO_DOCKER_BIN="${TMP_DIR}/nodocker"
mkdir -p "${NO_DOCKER_BIN}"
for tool in dirname tr date; do
  tool_path=$(command -v "$tool")
  ln -s "$tool_path" "${NO_DOCKER_BIN}/${tool}"
done
run_cmd env PATH="${NO_DOCKER_BIN}" /bin/sh "${PUSH_SCRIPT}" --registry ghcr.io/owner --tag 2026-12-22-abc
if [ "$LAST_RC" -eq 0 ]; then
  echo "FAIL [missing-docker]: expected non-zero exit code" >&2
  FAIL_COUNT=$((FAIL_COUNT + 1))
elif assert_contains "$LAST_OUT" "'docker' CLI not found" "missing-docker"; then
  PASS_COUNT=$((PASS_COUNT + 1))
fi

# 21. --help exits 0
if run_expect_ok "help-flag" "${PUSH_SCRIPT}" --help; then
  if assert_contains "$LAST_OUT" "Usage:" "help-flag"; then
    PASS_COUNT=$((PASS_COUNT + 1))
  fi
fi

# 22. Unknown flag exits non-zero
run_expect_fail "unknown-flag" "unknown argument" "${PUSH_SCRIPT}" --bogus

echo "push-image_test.sh: ${PASS_COUNT} passed, ${FAIL_COUNT} failed"
[ "$FAIL_COUNT" -eq 0 ]
