#!/bin/sh
# Unit/integration tests for scripts/seed-db.sh using stubbed kubectl and python3 sqlite3.

set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
REPO_ROOT=$(CDPATH= cd -- "${SCRIPT_DIR}/.." && pwd)
SEED_SCRIPT="${SCRIPT_DIR}/seed-db.sh"

TMP_DIR=$(mktemp -d)
trap 'rm -rf "${TMP_DIR}"' EXIT

STUB_BIN="${TMP_DIR}/bin"
mkdir -p "${STUB_BIN}"

KUBECTL_LOG="${TMP_DIR}/kubectl.log"
POD_CONFIG_FILE="${TMP_DIR}/pod_config.json"
POD_CONFIG_FAIL_FILE="${TMP_DIR}/pod_config_fail"
POD_SQLITE_FAIL_FILE="${TMP_DIR}/pod_sqlite_fail"
TEST_DB="${TMP_DIR}/wordle_history.db"
LAST_SQL_FILE="${TMP_DIR}/last_seed.sql"

cat > "${STUB_BIN}/kubectl" <<EOF
#!/bin/sh
set -eu
printf '%s\n' "\$*" >> "${KUBECTL_LOG}"

# Strip optional -n <ns>
if [ "\${1:-}" = "-n" ]; then
  shift 2
fi

case "\${1:-}" in
  exec)
    shift
    use_stdin=0
    while [ "\$#" -gt 0 ]; do
      case "\$1" in
        -i)
          use_stdin=1
          shift
          ;;
        -c)
          shift 2
          ;;
        --)
          shift
          break
          ;;
        *)
          shift
          ;;
      esac
    done
    case "\${1:-}" in
      cat)
        if [ -f "${POD_CONFIG_FAIL_FILE}" ]; then
          echo "cat: can't open '\${2:-}': No such file or directory" >&2
          exit 1
        fi
        cat "${POD_CONFIG_FILE}"
        exit 0
        ;;
      sqlite3)
        if [ -f "${POD_SQLITE_FAIL_FILE}" ]; then
          echo "error: unable to execute sqlite3 in pod" >&2
          exit 1
        fi
        db_target="\${2:-}"
        if [ "\${use_stdin}" -ne 1 ]; then
          echo "expected kubectl exec -i for sqlite3" >&2
          exit 1
        fi
        cat > "${LAST_SQL_FILE}"
        python3 - "${TEST_DB}" "${LAST_SQL_FILE}" "\${db_target}" <<'PY'
import sqlite3
import sys

test_db, sql_path, db_target = sys.argv[1], sys.argv[2], sys.argv[3]
if not db_target:
    raise SystemExit("missing db target")
with open(sql_path, "r", encoding="utf-8") as f:
    lines = [line for line in f if not line.lstrip().startswith(".")]
sql = "".join(lines)
conn = sqlite3.connect(test_db)
conn.executescript(sql)
conn.close()
PY
        exit 0
        ;;
      *)
        echo "unexpected kubectl exec command: \$*" >&2
        exit 1
        ;;
    esac
    ;;
  *)
    echo "unexpected kubectl subcommand: \$*" >&2
    exit 1
    ;;
esac
EOF
chmod +x "${STUB_BIN}/kubectl"

PASS_COUNT=0
FAIL_COUNT=0
LAST_OUT=""
LAST_RC=0

reset_stubs() {
  rm -f "${KUBECTL_LOG}" "${POD_CONFIG_FAIL_FILE}" "${POD_SQLITE_FAIL_FILE}" "${TEST_DB}" "${LAST_SQL_FILE}"
  cat > "${POD_CONFIG_FILE}" <<'JSON'
{
  "bot_token": "Bot mock-token",
  "channel_id": "100000000000000001",
  "timezone": "America/New_York"
}
JSON
}

init_test_db() {
  {
    cat <<'SQL'
CREATE TABLE users (
  user_id TEXT NOT NULL CHECK(user_id <> ''),
  display_name TEXT NOT NULL CHECK(display_name <> ''),
  PRIMARY KEY (user_id)
);
CREATE TABLE submissions (
  thread_date TEXT NOT NULL CHECK(thread_date <> ''),
  user_id TEXT NOT NULL CHECK(user_id <> ''),
  guesses INTEGER NOT NULL CHECK(guesses >= -1),
  submitted_at TEXT,
  source TEXT NOT NULL CHECK(source <> ''),
  PRIMARY KEY (thread_date, user_id)
);
CREATE TABLE reminders (
  thread_date TEXT NOT NULL CHECK(thread_date <> ''),
  reminded_at TEXT,
  PRIMARY KEY (thread_date)
);
INSERT INTO users (user_id, display_name) VALUES ('123456789012345678', 'Custom Alice');
INSERT INTO users (user_id, display_name) VALUES ('999999999999999999', 'Zoe');
INSERT INTO submissions (thread_date, user_id, guesses, submitted_at, source)
  VALUES ('2026-12-26', '123456789012345678', 1, '2026-12-26T10:00:00Z', 'tracked-submission');
INSERT INTO reminders (thread_date, reminded_at)
  VALUES ('2026-12-26', '2026-12-26T17:00:00Z');
SQL
    cat
  } | python3 -c '
import sqlite3
import sys

conn = sqlite3.connect(sys.argv[1])
conn.executescript(sys.stdin.read())
conn.commit()
conn.close()
' "${TEST_DB}"
}

run_cmd() {
  set +e
  LAST_OUT=$("$@" 2>&1)
  LAST_RC=$?
  set -e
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

run_expect_fail() {
  label="$1"
  expected_msg="$2"
  shift 2
  run_cmd "$@"
  if [ "$LAST_RC" -eq 0 ]; then
    echo "FAIL [${label}]: expected non-zero exit code, got 0" >&2
    echo "  output: ${LAST_OUT}" >&2
    FAIL_COUNT=$((FAIL_COUNT + 1))
    return 1
  fi
  if assert_contains "$LAST_OUT" "$expected_msg" "$label"; then
    PASS_COUNT=$((PASS_COUNT + 1))
  fi
}

# 1. --help exits 0 and prints Usage including --reset
if run_expect_ok "help-flag" "${SEED_SCRIPT}" --help; then
  if assert_contains "$LAST_OUT" "Usage:" "help-flag" \
    && assert_contains "$LAST_OUT" "--reset" "help-flag-reset"; then
    PASS_COUNT=$((PASS_COUNT + 1))
  fi
fi

# 2. Unknown flag exits non-zero (exit 2)
run_expect_fail "unknown-flag" "unknown argument" "${SEED_SCRIPT}" --bogus

# 3. Missing kubectl CLI exits non-zero
NO_KUBECTL_BIN="${TMP_DIR}/nokubectl"
mkdir -p "${NO_KUBECTL_BIN}"
for tool in dirname tr sed awk date cat; do
  tool_path=$(command -v "$tool")
  ln -s "$tool_path" "${NO_KUBECTL_BIN}/${tool}"
done
run_cmd env PATH="${NO_KUBECTL_BIN}" /bin/sh "${SEED_SCRIPT}"
if [ "$LAST_RC" -eq 0 ]; then
  echo "FAIL [missing-kubectl]: expected non-zero exit code, got 0" >&2
  FAIL_COUNT=$((FAIL_COUNT + 1))
elif assert_contains "$LAST_OUT" "'kubectl' CLI not found" "missing-kubectl"; then
  PASS_COUNT=$((PASS_COUNT + 1))
fi

# 4. Invalid --today date rejected (exit 2)
run_expect_fail "invalid-today" "invalid --today" "${SEED_SCRIPT}" --print-sql --timezone America/New_York --today 2026-13-45

# 5. Timezone resolved from compact single-line pod config.json
reset_stubs
printf '{"bot_token":"Bot x","channel_id":"1","timezone":"America/Chicago"}\n' > "${POD_CONFIG_FILE}"
if run_expect_ok "tz-from-compact-config" env PATH="${STUB_BIN}:${PATH}" "${SEED_SCRIPT}" --today 2026-12-26; then
  if assert_contains "$LAST_OUT" "timezone=America/Chicago" "tz-from-compact-config"; then
    PASS_COUNT=$((PASS_COUNT + 1))
  fi
fi

# 6. Missing or unreadable config.json falls back to America/New_York
reset_stubs
touch "${POD_CONFIG_FAIL_FILE}"
if run_expect_ok "tz-fallback-unreadable" env PATH="${STUB_BIN}:${PATH}" "${SEED_SCRIPT}" --today 2026-12-26; then
  if assert_contains "$LAST_OUT" "timezone=America/New_York" "tz-fallback-unreadable"; then
    PASS_COUNT=$((PASS_COUNT + 1))
  fi
fi

# 7. Invalid timezone in config.json falls back to America/New_York
reset_stubs
printf '{"timezone":"Not/A_Real_Zone"}\n' > "${POD_CONFIG_FILE}"
if run_expect_ok "tz-fallback-invalid" env PATH="${STUB_BIN}:${PATH}" "${SEED_SCRIPT}" --today 2026-12-26; then
  if assert_contains "$LAST_OUT" "timezone=America/New_York" "tz-fallback-invalid"; then
    PASS_COUNT=$((PASS_COUNT + 1))
  fi
fi

# 8. kubectl exec failure when running sqlite3 exits non-zero cleanly
reset_stubs
touch "${POD_SQLITE_FAIL_FILE}"
run_expect_fail "kubectl-sqlite-fail" "failed to execute seed SQL" env PATH="${STUB_BIN}:${PATH}" "${SEED_SCRIPT}" --today 2026-12-26

# 9. --print-sql emits WAL + busy_timeout + BEGIN IMMEDIATE + ON CONFLICT DO NOTHING + COMMIT
if run_expect_ok "print-sql-transaction" "${SEED_SCRIPT}" --print-sql --timezone America/New_York --today 2026-12-26; then
  if assert_contains "$LAST_OUT" "PRAGMA busy_timeout=5000;" "sql-busy-timeout" \
    && assert_contains "$LAST_OUT" "PRAGMA journal_mode=WAL;" "sql-wal" \
    && assert_contains "$LAST_OUT" "BEGIN IMMEDIATE;" "sql-begin" \
    && assert_contains "$LAST_OUT" "ON CONFLICT DO NOTHING;" "sql-on-conflict" \
    && assert_contains "$LAST_OUT" "COMMIT;" "sql-commit"; then
    PASS_COUNT=$((PASS_COUNT + 1))
  fi
fi

# 10. Full execution populates 5 users, 45-day rolling window (225 submissions, 45 reminders),
# all scores 1..6, 7, -1, seed-submission/seed-missing provenance, and reminded submissions
reset_stubs
if run_expect_ok "seed-populates-db" env PATH="${STUB_BIN}:${PATH}" "${SEED_SCRIPT}" --today 2026-12-26; then
  if python3 - "${TEST_DB}" <<'PY'
import sqlite3
import sys

conn = sqlite3.connect(sys.argv[1])
users = conn.execute("SELECT user_id, display_name FROM users ORDER BY user_id").fetchall()
expected_users = [
    ("123456789012345678", "Alice"),
    ("234567890123456789", "Bob"),
    ("345678901234567890", "Carol"),
    ("456789012345678901", "Dave"),
    ("567890123456789012", "Eve"),
]
assert users == expected_users, f"unexpected users: {users}"

min_d, max_d, rem_cnt = conn.execute(
    "SELECT MIN(thread_date), MAX(thread_date), COUNT(*) FROM reminders"
).fetchone()
assert (min_d, max_d, rem_cnt) == ("2026-11-12", "2026-12-26", 45), (min_d, max_d, rem_cnt)

sub_cnt = conn.execute("SELECT COUNT(*) FROM submissions").fetchone()[0]
assert sub_cnt == 225, f"expected 225 submissions, got {sub_cnt}"

distinct_guesses = {
    row[0] for row in conn.execute("SELECT DISTINCT guesses FROM submissions").fetchall()
}
assert distinct_guesses == {1, 2, 3, 4, 5, 6, 7, -1}, f"missing guesses: {distinct_guesses}"

bad_missing = conn.execute(
    "SELECT COUNT(*) FROM submissions WHERE guesses = -1 AND (submitted_at IS NOT NULL OR source != 'seed-missing')"
).fetchone()[0]
assert bad_missing == 0, f"invalid missing rows: {bad_missing}"

bad_sub = conn.execute(
    "SELECT COUNT(*) FROM submissions WHERE guesses != -1 AND (submitted_at IS NULL OR source != 'seed-submission')"
).fetchone()[0]
assert bad_sub == 0, f"invalid submission rows: {bad_sub}"

reminded_after = conn.execute(
    """
    SELECT COUNT(*)
    FROM submissions s
    JOIN reminders r ON r.thread_date = s.thread_date
    WHERE s.submitted_at IS NOT NULL
      AND r.reminded_at IS NOT NULL
      AND s.submitted_at > r.reminded_at
    """
).fetchone()[0]
assert reminded_after > 0, "expected at least one submission after reminder timestamp"
conn.close()
PY
  then
    PASS_COUNT=$((PASS_COUNT + 1))
  else
    echo "FAIL [seed-populates-db]: database verification failed" >&2
    FAIL_COUNT=$((FAIL_COUNT + 1))
  fi
fi

# 11. Conflict preservation & idempotency: existing rows survive repeated seed runs
reset_stubs
init_test_db </dev/null
if run_expect_ok "seed-preserves-run1" env PATH="${STUB_BIN}:${PATH}" "${SEED_SCRIPT}" --today 2026-12-26 \
  && run_expect_ok "seed-preserves-run2" env PATH="${STUB_BIN}:${PATH}" "${SEED_SCRIPT}" --today 2026-12-26; then
  if python3 - "${TEST_DB}" <<'PY'
import sqlite3
import sys

conn = sqlite3.connect(sys.argv[1])
assert conn.execute("SELECT COUNT(*) FROM users").fetchone()[0] == 6
assert conn.execute("SELECT display_name FROM users WHERE user_id = '123456789012345678'").fetchone()[0] == "Custom Alice"
assert conn.execute("SELECT display_name FROM users WHERE user_id = '999999999999999999'").fetchone()[0] == "Zoe"
assert conn.execute(
    "SELECT guesses, submitted_at, source FROM submissions WHERE thread_date = '2026-12-26' AND user_id = '123456789012345678'"
).fetchone() == (1, "2026-12-26T10:00:00Z", "tracked-submission")
assert conn.execute(
    "SELECT reminded_at FROM reminders WHERE thread_date = '2026-12-26'"
).fetchone()[0] == "2026-12-26T17:00:00Z"
assert conn.execute("SELECT COUNT(*) FROM submissions").fetchone()[0] == 225
assert conn.execute("SELECT COUNT(*) FROM reminders").fetchone()[0] == 45
conn.close()
PY
  then
    PASS_COUNT=$((PASS_COUNT + 1))
  else
    echo "FAIL [seed-preserves-conflicts]: existing rows were not preserved" >&2
    FAIL_COUNT=$((FAIL_COUNT + 1))
  fi
fi

# 12. Custom namespace/deployment/container/config/db-path arguments forwarded to kubectl
reset_stubs
if run_expect_ok "custom-kubectl-args" env PATH="${STUB_BIN}:${PATH}" \
  "${SEED_SCRIPT}" --namespace wordle-dev --deployment custom-deploy --container custom-ctr --config /etc/cfg.json --db-path /data/test.db --today 2026-12-26; then
  kubectl_calls=$(cat "${KUBECTL_LOG}")
  if assert_contains "$kubectl_calls" "-n wordle-dev exec deploy/custom-deploy -c custom-ctr -- cat /etc/cfg.json" "custom-args-cat" \
    && assert_contains "$kubectl_calls" "-n wordle-dev exec -i deploy/custom-deploy -c custom-ctr -- sqlite3 /data/test.db" "custom-args-sqlite"; then
    PASS_COUNT=$((PASS_COUNT + 1))
  fi
fi

# 13. Relative today date uses resolved timezone from server config
reset_stubs
printf '{"timezone":"Pacific/Honolulu"}\n' > "${POD_CONFIG_FILE}"
expected_honolulu_today=$(TZ="Pacific/Honolulu" date +%Y-%m-%d)
if run_expect_ok "tz-relative-today" env PATH="${STUB_BIN}:${PATH}" "${SEED_SCRIPT}"; then
  if assert_contains "$LAST_OUT" "timezone=Pacific/Honolulu" "tz-relative-name" \
    && assert_contains "$LAST_OUT" "window_end=${expected_honolulu_today}" "tz-relative-today"; then
    PASS_COUNT=$((PASS_COUNT + 1))
  fi
fi

# 14. --print-sql without --reset omits DELETE statements; with --reset emits DELETEs inside BEGIN IMMEDIATE ... COMMIT
if run_expect_ok "print-sql-no-reset" "${SEED_SCRIPT}" --print-sql --timezone America/New_York --today 2026-12-26; then
  case "$LAST_OUT" in
    *"DELETE FROM"*)
      echo "FAIL [print-sql-no-reset]: insert-only SQL must not contain DELETE FROM" >&2
      FAIL_COUNT=$((FAIL_COUNT + 1))
      ;;
    *)
      PASS_COUNT=$((PASS_COUNT + 1))
      ;;
  esac
fi

if run_expect_ok "print-sql-reset" "${SEED_SCRIPT}" --print-sql --reset --timezone America/New_York --today 2026-12-26; then
  if assert_contains "$LAST_OUT" "PRAGMA busy_timeout=5000;" "reset-sql-busy-timeout" \
    && assert_contains "$LAST_OUT" "PRAGMA journal_mode=WAL;" "reset-sql-wal" \
    && assert_contains "$LAST_OUT" "BEGIN IMMEDIATE;" "reset-sql-begin" \
    && assert_contains "$LAST_OUT" "DELETE FROM submissions;" "reset-sql-del-sub" \
    && assert_contains "$LAST_OUT" "DELETE FROM reminders;" "reset-sql-del-rem" \
    && assert_contains "$LAST_OUT" "DELETE FROM users;" "reset-sql-del-users" \
    && assert_contains "$LAST_OUT" "COMMIT;" "reset-sql-commit"; then
    if printf '%s\n' "${LAST_OUT}" | python3 -c '
import sys
sql = sys.stdin.read()
begin_idx = sql.index("BEGIN IMMEDIATE;")
del_sub_idx = sql.index("DELETE FROM submissions;")
del_rem_idx = sql.index("DELETE FROM reminders;")
del_usr_idx = sql.index("DELETE FROM users;")
ins_idx = sql.index("INSERT INTO users")
commit_idx = sql.index("COMMIT;")
assert begin_idx < del_sub_idx < ins_idx < commit_idx
assert begin_idx < del_rem_idx < ins_idx < commit_idx
assert begin_idx < del_usr_idx < ins_idx < commit_idx
'
    then
      PASS_COUNT=$((PASS_COUNT + 1))
    else
      echo "FAIL [print-sql-reset]: DELETE statements not ordered inside BEGIN IMMEDIATE ... COMMIT before INSERTs" >&2
      FAIL_COUNT=$((FAIL_COUNT + 1))
    fi
  fi
fi

# 15. --reset wipes all existing rows (extra users, custom names, scanned submissions/reminders, out-of-window rows) and reseeds fresh dataset over WAL mode
reset_stubs
init_test_db <<'SQL'
PRAGMA journal_mode=WAL;
INSERT INTO submissions (thread_date, user_id, guesses, submitted_at, source)
  VALUES ('2026-01-01', '999999999999999999', 2, '2026-01-01T10:00:00Z', 'tracked-submission');
INSERT INTO reminders (thread_date, reminded_at)
  VALUES ('2026-01-01', '2026-01-01T17:00:00Z');
SQL
if run_expect_ok "seed-reset-wipes-and-reseeds" env PATH="${STUB_BIN}:${PATH}" "${SEED_SCRIPT}" --reset --today 2026-12-26; then
  if assert_contains "$LAST_OUT" "Seeded database (reset):" "reset-summary-output"; then
    if python3 - "${TEST_DB}" <<'PY'
import sqlite3
import sys

conn = sqlite3.connect(sys.argv[1])
users = conn.execute("SELECT user_id, display_name FROM users ORDER BY user_id").fetchall()
expected_users = [
    ("123456789012345678", "Alice"),
    ("234567890123456789", "Bob"),
    ("345678901234567890", "Carol"),
    ("456789012345678901", "Dave"),
    ("567890123456789012", "Eve"),
]
assert users == expected_users, f"unexpected users after reset: {users}"

assert conn.execute("SELECT COUNT(*) FROM users").fetchone()[0] == 5
assert conn.execute("SELECT COUNT(*) FROM submissions").fetchone()[0] == 225
assert conn.execute("SELECT COUNT(*) FROM reminders").fetchone()[0] == 45
assert conn.execute("SELECT COUNT(*) FROM submissions WHERE user_id = '999999999999999999' OR thread_date = '2026-01-01'").fetchone()[0] == 0
assert conn.execute("SELECT COUNT(*) FROM reminders WHERE thread_date = '2026-01-01'").fetchone()[0] == 0
assert conn.execute("SELECT COUNT(*) FROM submissions WHERE source = 'tracked-submission'").fetchone()[0] == 0
assert conn.execute(
    "SELECT guesses, submitted_at, source FROM submissions WHERE thread_date = '2026-12-26' AND user_id = '123456789012345678'"
).fetchone() == (3, "2026-12-26T19:10:00Z", "seed-submission")
assert conn.execute(
    "SELECT reminded_at FROM reminders WHERE thread_date = '2026-12-26'"
).fetchone()[0] == "2026-12-26T18:00:00Z"
conn.close()
PY
    then
      PASS_COUNT=$((PASS_COUNT + 1))
    else
      echo "FAIL [seed-reset-wipes-and-reseeds]: database verification failed" >&2
      FAIL_COUNT=$((FAIL_COUNT + 1))
    fi
  fi
fi

# 16. --reset works on a brand-new empty database file
reset_stubs
if run_expect_ok "seed-reset-empty-db" env PATH="${STUB_BIN}:${PATH}" "${SEED_SCRIPT}" --reset --today 2026-12-26; then
  if python3 - "${TEST_DB}" <<'PY'
import sqlite3
import sys

conn = sqlite3.connect(sys.argv[1])
assert conn.execute("SELECT COUNT(*) FROM users").fetchone()[0] == 5
assert conn.execute("SELECT COUNT(*) FROM submissions").fetchone()[0] == 225
assert conn.execute("SELECT COUNT(*) FROM reminders").fetchone()[0] == 45
conn.close()
PY
  then
    PASS_COUNT=$((PASS_COUNT + 1))
  else
    echo "FAIL [seed-reset-empty-db]: database verification failed" >&2
    FAIL_COUNT=$((FAIL_COUNT + 1))
  fi
fi

# 17. Empty CLI option values are rejected with exit code 2
for flag in --deployment --container --namespace --config --db-path --timezone --today; do
  run_cmd "${SEED_SCRIPT}" "${flag}" ""
  if [ "$LAST_RC" -ne 2 ]; then
    echo "FAIL [empty-${flag}-space]: expected exit code 2, got ${LAST_RC}" >&2
    FAIL_COUNT=$((FAIL_COUNT + 1))
  elif assert_contains "$LAST_OUT" "requires a non-empty value" "empty-${flag}-space"; then
    PASS_COUNT=$((PASS_COUNT + 1))
  fi

  run_cmd "${SEED_SCRIPT}" "${flag}="
  if [ "$LAST_RC" -ne 2 ]; then
    echo "FAIL [empty-${flag}-eq]: expected exit code 2, got ${LAST_RC}" >&2
    FAIL_COUNT=$((FAIL_COUNT + 1))
  elif assert_contains "$LAST_OUT" "requires a non-empty value" "empty-${flag}-eq"; then
    PASS_COUNT=$((PASS_COUNT + 1))
  fi
done

# 18. Hardened timezone validation rejects leading/trailing/double slashes, '.' segments, and non-TZif files
for bad_tz in "/America/New_York" "America/New_York/" "America//New_York" "." "./UTC" "America/./New_York" "America/New_York/."; do
  run_cmd "${SEED_SCRIPT}" --print-sql --timezone "${bad_tz}" --today 2026-12-26
  if [ "$LAST_RC" -ne 2 ]; then
    echo "FAIL [bad-tz-${bad_tz}]: expected exit code 2, got ${LAST_RC}" >&2
    FAIL_COUNT=$((FAIL_COUNT + 1))
  elif assert_contains "$LAST_OUT" "invalid --timezone" "bad-tz-${bad_tz}"; then
    PASS_COUNT=$((PASS_COUNT + 1))
  fi
done
if [ -d "/usr/share/zoneinfo" ]; then
  for non_tzif in "zone.tab" "leap-seconds.list"; do
    if [ -f "/usr/share/zoneinfo/${non_tzif}" ]; then
      run_cmd "${SEED_SCRIPT}" --print-sql --timezone "${non_tzif}" --today 2026-12-26
      if [ "$LAST_RC" -ne 2 ]; then
        echo "FAIL [non-tzif-${non_tzif}]: expected exit code 2, got ${LAST_RC}" >&2
        FAIL_COUNT=$((FAIL_COUNT + 1))
      elif assert_contains "$LAST_OUT" "invalid --timezone" "non-tzif-${non_tzif}"; then
        PASS_COUNT=$((PASS_COUNT + 1))
      fi
    fi
  done
fi

# 19. generate_seed_sql failure is not masked and aborts before invoking kubectl exec sqlite3
reset_stubs
FAIL_AWK_BIN="${TMP_DIR}/failawk"
mkdir -p "${FAIL_AWK_BIN}"
cat > "${FAIL_AWK_BIN}/awk" <<'AWK'
#!/bin/sh
echo "stubbed awk failure" >&2
exit 1
AWK
chmod +x "${FAIL_AWK_BIN}/awk"
run_cmd env PATH="${FAIL_AWK_BIN}:${STUB_BIN}:${PATH}" "${SEED_SCRIPT}" --timezone America/New_York
if [ "$LAST_RC" -eq 0 ]; then
  echo "FAIL [generate-sql-failure]: expected non-zero exit code, got 0" >&2
  FAIL_COUNT=$((FAIL_COUNT + 1))
elif assert_contains "$LAST_OUT" "failed to generate seed SQL" "generate-sql-failure"; then
  if [ -f "${KUBECTL_LOG}" ] && grep -q "sqlite3" "${KUBECTL_LOG}"; then
    echo "FAIL [generate-sql-failure]: kubectl exec sqlite3 should not be invoked when SQL generation fails" >&2
    FAIL_COUNT=$((FAIL_COUNT + 1))
  else
    PASS_COUNT=$((PASS_COUNT + 1))
  fi
fi

echo "seed-db_test.sh: ${PASS_COUNT} passed, ${FAIL_COUNT} failed"
[ "$FAIL_COUNT" -eq 0 ]
