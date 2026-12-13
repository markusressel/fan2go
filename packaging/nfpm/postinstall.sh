#!/bin/sh
# fan2go .deb/.rpm: runs after install and upgrade.
# It creates the fan2go user for cmd fans and sensors (systemd-sysusers).
# A new installation is not enabled or started: create /etc/fan2go/fan2go.yaml first (example:
# /usr/share/doc/fan2go/fan2go.yaml.example), then run
#   sudo systemctl enable --now fan2go
# An upgrade restarts the service if it is running (deb: "configure" with the old version, rpm: $1 >= 2), but only if
# the new version accepts the config. Otherwise the old version keeps running and a warning is printed.
set -e

# Creates the fan2go user (packaging/sysusers/fan2go.conf), which the commands of cmd fans and sensors run as, before
# the config of an upgrade is validated: the validation checks that it exists.
if command -v systemd-sysusers > /dev/null 2>&1; then
  systemd-sysusers /usr/lib/sysusers.d/fan2go.conf > /dev/null 2>&1 || echo "fan2go: WARNING: unable to create the fan2go user" \
    "with systemd-sysusers, cmd fans and sensors without runAsRoot won't run" >&2
fi

# Prints the config file passed to fan2go with -c/--config in the service's ExecStart (including drop-ins), or
# nothing if there is none.
service_config_file() {
  # "{ path=/usr/bin/fan2go ; argv[]=/usr/bin/fan2go -c /etc/fan2go/fan2go.yaml --no-style ; ... }"
  argv="$(systemctl show -p ExecStart --value fan2go.service 2> /dev/null |
    sed -n 's/.*argv\[\]=\([^;]*\);.*/\1/p' | head -n 1)"
  next_is_config=false
  config_arg=""
  # word splitting is intended (paths with spaces are not supported), globbing is not
  set -f
  for arg in ${argv}; do
    if [ "${next_is_config}" = true ]; then
      config_arg="${arg}"
      break
    fi
    case "${arg}" in
      -c | --config) next_is_config=true ;;
      --config=*)
        config_arg="${arg#--config=}"
        break
        ;;
      -c?*)
        config_arg="${arg#-c}"
        break
        ;;
    esac
  done
  set +f
  [ -z "${config_arg}" ] || printf '%s\n' "${config_arg}"
}

# Restarts fan2go.service if it is running and the new version accepts its config.
restart_if_config_valid() {
  systemctl is-active --quiet fan2go.service > /dev/null 2>&1 || return 0

  config_file="$(service_config_file)"
  # like the service: the working directory is / (fan2go also looks for ./fan2go.yaml without -c)
  if [ -n "${config_file}" ]; then
    output="$(cd / && fan2go --no-style -c "${config_file}" config validate 2>&1)" && status=0 || status=$?
  else
    output="$(cd / && fan2go --no-style config validate 2>&1)" && status=0 || status=$?
  fi

  if [ "${status}" -ne 0 ]; then
    {
      echo "fan2go: WARNING: the new version of fan2go rejects the config of fan2go.service" \
        "(config file: ${config_file:-none given with -c in ExecStart, searched like the service};" \
        "fan2go config validate exited with ${status}):"
      printf '%s\n' "${output}" | sed 's/^/  /'
      echo "fan2go: fan2go.service was NOT restarted. The old version keeps running until the next restart."
      echo "fan2go: Fix the config (check it with 'sudo fan2go${config_file:+ -c ${config_file}} config validate')," \
        "then run 'sudo systemctl restart fan2go'."
    } >&2
    return 0
  fi

  systemctl try-restart fan2go.service > /dev/null 2>&1 || true
}

if [ -d /run/systemd/system ]; then
  systemctl daemon-reload > /dev/null 2>&1 || true

  upgrade=false
  case "$1" in
    configure)
      [ -z "$2" ] || upgrade=true
      ;;
    [0-9]*)
      [ "$1" -lt 2 ] || upgrade=true
      ;;
  esac
  if [ "${upgrade}" = true ]; then
    restart_if_config_valid
  fi
fi

exit 0
