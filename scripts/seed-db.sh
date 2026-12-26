#!/bin/sh
# Seed the running discord-wordle-bot server pod's SQLite database with
# deterministic fake Tracked users and 45 days of Submissions and Reminders.
# Defaults to insert-only mode (preserving existing rows); pass --reset to
# delete all rows from submissions, reminders, and users before seeding.

set -eu

DEFAULT_DEPLOYMENT="discord-wordle-bot-server"
DEFAULT_CONTAINER="discord-wordle-bot"
DEFAULT_CONFIG_PATH="/app/config.json"
DEFAULT_DB_PATH="/app/db/wordle_history.db"
DEFAULT_TIMEZONE="America/New_York"

DEPLOYMENT="${DEFAULT_DEPLOYMENT}"
CONTAINER="${DEFAULT_CONTAINER}"
NAMESPACE=""
CONFIG_PATH="${DEFAULT_CONFIG_PATH}"
DB_PATH="${DEFAULT_DB_PATH}"
TIMEZONE_OVERRIDE=""
TODAY_OVERRIDE=""
PRINT_SQL=0
RESET_MODE=0

usage() {
  cat <<EOF
Usage: $0 [options]

Seed Tracked users, Submissions, and Reminders into the running server pod's
SQLite database. Defaults to insert-only mode (existing rows are preserved);
pass --reset to delete all existing rows before seeding.

Options:
  --deployment <name>   Kubernetes Deployment name (default: ${DEFAULT_DEPLOYMENT}).
  --container <name>    Container name in the pod (default: ${DEFAULT_CONTAINER}).
  --namespace <ns>      Kubernetes namespace (default: current kubectl context).
  --config <path>       Config file path inside the container (default: ${DEFAULT_CONFIG_PATH}).
  --db-path <path>      SQLite database path inside the container (default: ${DEFAULT_DB_PATH}).
  --timezone <tz>       Override IANA timezone instead of reading server config.
  --today <YYYY-MM-DD>  Override today's date in the resolved timezone.
  --reset               Delete all rows from submissions, reminders, and users before seeding.
  --print-sql           Print generated SQL to stdout instead of executing in pod.
  -h, --help            Show this help message.
EOF
}

require_value() {
  if [ "$#" -lt 2 ]; then
    echo "Error: $1 requires a value." >&2
    exit 2
  fi
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --deployment)
      require_value "$@"
      DEPLOYMENT="$2"
      shift 2
      ;;
    --deployment=*)
      DEPLOYMENT="${1#--deployment=}"
      shift
      ;;
    --container)
      require_value "$@"
      CONTAINER="$2"
      shift 2
      ;;
    --container=*)
      CONTAINER="${1#--container=}"
      shift
      ;;
    --namespace)
      require_value "$@"
      NAMESPACE="$2"
      shift 2
      ;;
    --namespace=*)
      NAMESPACE="${1#--namespace=}"
      shift
      ;;
    --config)
      require_value "$@"
      CONFIG_PATH="$2"
      shift 2
      ;;
    --config=*)
      CONFIG_PATH="${1#--config=}"
      shift
      ;;
    --db-path)
      require_value "$@"
      DB_PATH="$2"
      shift 2
      ;;
    --db-path=*)
      DB_PATH="${1#--db-path=}"
      shift
      ;;
    --timezone)
      require_value "$@"
      TIMEZONE_OVERRIDE="$2"
      shift 2
      ;;
    --timezone=*)
      TIMEZONE_OVERRIDE="${1#--timezone=}"
      shift
      ;;
    --today)
      require_value "$@"
      TODAY_OVERRIDE="$2"
      shift 2
      ;;
    --today=*)
      TODAY_OVERRIDE="${1#--today=}"
      shift
      ;;
    --print-sql)
      PRINT_SQL=1
      shift
      ;;
    --reset)
      RESET_MODE=1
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

if [ "$PRINT_SQL" -eq 0 ] || [ -z "$TIMEZONE_OVERRIDE" ]; then
  if ! command -v kubectl >/dev/null 2>&1; then
    echo "Error: 'kubectl' CLI not found in PATH." >&2
    exit 1
  fi
fi

run_kubectl_exec() {
  use_stdin="$1"
  shift
  if [ -n "$NAMESPACE" ]; then
    if [ "$use_stdin" -eq 1 ]; then
      kubectl -n "$NAMESPACE" exec -i "deploy/${DEPLOYMENT}" -c "${CONTAINER}" -- "$@"
    else
      kubectl -n "$NAMESPACE" exec "deploy/${DEPLOYMENT}" -c "${CONTAINER}" -- "$@"
    fi
  else
    if [ "$use_stdin" -eq 1 ]; then
      kubectl exec -i "deploy/${DEPLOYMENT}" -c "${CONTAINER}" -- "$@"
    else
      kubectl exec "deploy/${DEPLOYMENT}" -c "${CONTAINER}" -- "$@"
    fi
  fi
}

is_valid_timezone() {
  tz="$1"
  if [ -z "$tz" ]; then
    return 1
  fi
  case "$tz" in
    *[!A-Za-z0-9_/+.-]*|*..*)
      return 1
      ;;
  esac
  if [ "$tz" = "UTC" ] || [ "$tz" = "Etc/UTC" ]; then
    return 0
  fi
  if [ -d "/usr/share/zoneinfo" ]; then
    [ -f "/usr/share/zoneinfo/${tz}" ]
    return $?
  fi
  TZ="$tz" date +%Y-%m-%d >/dev/null 2>&1
}

extract_timezone_from_json() {
  tr -d '\n\r' | sed -n 's/.*"timezone"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p'
}

resolve_timezone() {
  if [ -n "$TIMEZONE_OVERRIDE" ]; then
    if ! is_valid_timezone "$TIMEZONE_OVERRIDE"; then
      echo "Error: invalid --timezone '${TIMEZONE_OVERRIDE}'." >&2
      exit 2
    fi
    printf '%s' "$TIMEZONE_OVERRIDE"
    return 0
  fi

  cfg_json=""
  if cfg_json=$(run_kubectl_exec 0 cat "$CONFIG_PATH" 2>/dev/null); then
    parsed_tz=$(printf '%s' "$cfg_json" | extract_timezone_from_json || true)
    if [ -n "$parsed_tz" ] && is_valid_timezone "$parsed_tz"; then
      printf '%s' "$parsed_tz"
      return 0
    fi
  fi

  printf '%s' "$DEFAULT_TIMEZONE"
}

validate_date_yyyy_mm_dd() {
  date_str="$1"
  awk -v d="$date_str" '
    function is_leap(y) {
      return (y % 4 == 0 && (y % 100 != 0 || y % 400 == 0))
    }
    function days_from_civil(y, m, day,   era, yoe, doy, doe) {
      y -= (m <= 2) ? 1 : 0
      era = int((y >= 0 ? y : y - 399) / 400)
      yoe = y - era * 400
      doy = int((153 * (m + (m > 2 ? -3 : 9)) + 2) / 5) + day - 1
      doe = yoe * 365 + int(yoe / 4) - int(yoe / 100) + doy
      return era * 146097 + doe - 719468
    }
    function civil_from_days(z,   era, doe, yoe, y, doy, mp, day, m) {
      z += 719468
      era = int((z >= 0 ? z : z - 146096) / 146097)
      doe = z - era * 146097
      yoe = int((doe - int(doe / 1460) + int(doe / 36524) - int(doe / 146096)) / 365)
      y = yoe + era * 400
      doy = doe - (365 * yoe + int(yoe / 4) - int(yoe / 100))
      mp = int((5 * doy + 2) / 153)
      day = doy - int((153 * mp + 2) / 5) + 1
      m = mp + (mp < 10 ? 3 : -9)
      y += (m <= 2) ? 1 : 0
      return sprintf("%04d-%02d-%02d", y, m, day)
    }
    BEGIN {
      if (d !~ /^[0-9]{4}-[0-9]{2}-[0-9]{2}$/) {
        exit 1
      }
      split(d, p, "-")
      y = p[1] + 0
      m = p[2] + 0
      day = p[3] + 0
      if (m < 1 || m > 12 || day < 1 || day > 31) {
        exit 1
      }
      if (civil_from_days(days_from_civil(y, m, day)) != d) {
        exit 1
      }
      exit 0
    }
  '
}

generate_seed_sql() {
  today_date="$1"
  reset_mode="$2"
  awk -v today="$today_date" -v reset_mode="$reset_mode" '
    function days_from_civil(y, m, day,   era, yoe, doy, doe) {
      y -= (m <= 2) ? 1 : 0
      era = int((y >= 0 ? y : y - 399) / 400)
      yoe = y - era * 400
      doy = int((153 * (m + (m > 2 ? -3 : 9)) + 2) / 5) + day - 1
      doe = yoe * 365 + int(yoe / 4) - int(yoe / 100) + doy
      return era * 146097 + doe - 719468
    }
    function civil_from_days(z,   era, doe, yoe, y, doy, mp, day, m) {
      z += 719468
      era = int((z >= 0 ? z : z - 146096) / 146097)
      doe = z - era * 146097
      yoe = int((doe - int(doe / 1460) + int(doe / 36524) - int(doe / 146096)) / 365)
      y = yoe + era * 400
      doy = doe - (365 * yoe + int(yoe / 4) - int(yoe / 100))
      mp = int((5 * doy + 2) / 153)
      day = doy - int((153 * mp + 2) / 5) + 1
      m = mp + (mp < 10 ? 3 : -9)
      y += (m <= 2) ? 1 : 0
      return sprintf("%04d-%02d-%02d", y, m, day)
    }
    function score_for(offset, u,   idx) {
      if (offset == 0) {
        if (u == 0) return 3
        if (u == 1) return 4
        if (u == 2) return 7
        if (u == 3) return -1
        return 2
      }
      idx = offset % 10
      if (u == 0) {
        if (offset == 21) return 7
        if (offset == 33) return -1
        return u0[idx]
      }
      if (u == 1) {
        if (offset % 14 == 5) return -1
        return u1[idx]
      }
      if (u == 2) {
        return u2[idx]
      }
      if (u == 3) {
        return u3[idx]
      }
      if (offset % 15 == 7) return -1
      return u4[idx]
    }
    BEGIN {
      user_ids[0] = "123456789012345678"; user_names[0] = "Alice"
      user_ids[1] = "234567890123456789"; user_names[1] = "Bob"
      user_ids[2] = "345678901234567890"; user_names[2] = "Carol"
      user_ids[3] = "456789012345678901"; user_names[3] = "Dave"
      user_ids[4] = "567890123456789012"; user_names[4] = "Eve"

      # Deterministic per-user 10-day score cycles covering 1..6, 7 (X/6), and -1 (missing).
      split("3 2 4 3 1 3 4 2 5 3", tmp0, " "); for (i = 1; i <= 10; i++) u0[i - 1] = tmp0[i] + 0
      split("4 3 5 4 2 6 4 3 7 4", tmp1, " "); for (i = 1; i <= 10; i++) u1[i - 1] = tmp1[i] + 0
      split("5 6 4 7 3 5 6 2 -1 4", tmp2, " "); for (i = 1; i <= 10; i++) u2[i - 1] = tmp2[i] + 0
      split("4 5 -1 3 6 1 4 7 5 3", tmp3, " "); for (i = 1; i <= 10; i++) u3[i - 1] = tmp3[i] + 0
      split("2 4 3 5 3 4 6 2 4 7", tmp4, " "); for (i = 1; i <= 10; i++) u4[i - 1] = tmp4[i] + 0

      split(today, p, "-")
      today_days = days_from_civil(p[1] + 0, p[2] + 0, p[3] + 0)

      print ".bail on"
      print "PRAGMA busy_timeout=5000;"
      print "PRAGMA journal_mode=WAL;"
      print "BEGIN IMMEDIATE;"
      print "CREATE TABLE IF NOT EXISTS submissions ("
      print "  thread_date TEXT NOT NULL CHECK(thread_date <> '\'''\''),"
      print "  user_id TEXT NOT NULL CHECK(user_id <> '\'''\''),"
      print "  guesses INTEGER NOT NULL CHECK(guesses >= -1),"
      print "  submitted_at TEXT,"
      print "  source TEXT NOT NULL CHECK(source <> '\'''\''),"
      print "  PRIMARY KEY (thread_date, user_id)"
      print ");"
      print "CREATE TABLE IF NOT EXISTS reminders ("
      print "  thread_date TEXT NOT NULL CHECK(thread_date <> '\'''\''),"
      print "  reminded_at TEXT,"
      print "  PRIMARY KEY (thread_date)"
      print ");"
      print "CREATE TABLE IF NOT EXISTS users ("
      print "  user_id TEXT NOT NULL CHECK(user_id <> '\'''\''),"
      print "  display_name TEXT NOT NULL CHECK(display_name <> '\'''\''),"
      print "  PRIMARY KEY (user_id)"
      print ");"

      if (reset_mode == 1) {
        print "DELETE FROM submissions;"
        print "DELETE FROM reminders;"
        print "DELETE FROM users;"
      }

      for (u = 0; u < 5; u++) {
        printf "INSERT INTO users (user_id, display_name) VALUES ('\''%s'\'', '\''%s'\'') ON CONFLICT DO NOTHING;\n", user_ids[u], user_names[u]
      }

      for (offset = 44; offset >= 0; offset--) {
        d = civil_from_days(today_days - offset)
        has_reminder = (offset == 0 || (offset % 3 != 1)) ? 1 : 0
        if (has_reminder) {
          reminded_sql = sprintf("'\''%sT18:00:00Z'\''", d)
        } else {
          reminded_sql = "NULL"
        }
        printf "INSERT INTO reminders (thread_date, reminded_at) VALUES ('\''%s'\'', %s) ON CONFLICT DO NOTHING;\n", d, reminded_sql

        for (u = 0; u < 5; u++) {
          g = score_for(offset, u)
          if (g == -1) {
            sub_sql = "NULL"
            src = "seed-missing"
          } else {
            src = "seed-submission"
            if (has_reminder && ((offset == 0 && (u == 0 || u == 2)) || (offset > 0 && ((offset + u) % 2 == 0)))) {
              hh = 19
              mm = 10 + u * 9
            } else {
              hh = 13
              mm = 15 + u * 8
            }
            sub_sql = sprintf("'\''%sT%02d:%02d:00Z'\''", d, hh, mm)
          }
          printf "INSERT INTO submissions (thread_date, user_id, guesses, submitted_at, source) VALUES ('\''%s'\'', '\''%s'\'', %d, %s, '\''%s'\'') ON CONFLICT DO NOTHING;\n", d, user_ids[u], g, sub_sql, src
        }
      }

      print "COMMIT;"
    }
  '
}

RESOLVED_TZ=$(resolve_timezone)

if [ -n "$TODAY_OVERRIDE" ]; then
  if ! validate_date_yyyy_mm_dd "$TODAY_OVERRIDE"; then
    echo "Error: invalid --today '${TODAY_OVERRIDE}': expected real calendar date YYYY-MM-DD." >&2
    exit 2
  fi
  TODAY_DATE="$TODAY_OVERRIDE"
else
  TODAY_DATE=$(TZ="$RESOLVED_TZ" date +%Y-%m-%d)
fi

if [ "$PRINT_SQL" -eq 1 ]; then
  generate_seed_sql "$TODAY_DATE" "$RESET_MODE"
  exit 0
fi

if ! generate_seed_sql "$TODAY_DATE" "$RESET_MODE" | run_kubectl_exec 1 sqlite3 "$DB_PATH"; then
  echo "Error: failed to execute seed SQL against ${DEPLOYMENT} (${DB_PATH}); ensure 'tilt up' is running and the server pod is ready." >&2
  exit 1
fi

mode_label="insert-only"
if [ "$RESET_MODE" -eq 1 ]; then
  mode_label="reset"
fi

echo "Seeded database (${mode_label}): deployment=${DEPLOYMENT} db=${DB_PATH} timezone=${RESOLVED_TZ} window_end=${TODAY_DATE} days=45 users=5"
