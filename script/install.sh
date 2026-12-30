#!/usr/bin/env bash
# SPDX-License-Identifier: MIT
# Copyright (C) 2026 The go-zendure2mqtt Authors.
#
# go-zendure2mqtt — Linux installer.
#
# Downloads a release tarball from GitHub, verifies its SHA-256
# checksum, installs the binaries under /opt/go-zendure2mqtt, creates a
# dedicated `zendure` system user, runs an interactive wizard for the
# config fields that have no usable default (the units or the cloud token,
# the broker), and registers a hardened systemd service.
#
# Designed for the curl|bash idiom:
#
#   curl -sSfL https://raw.githubusercontent.com/SukramJ/go-zendure2mqtt/main/script/install.sh | sudo bash
#
# Pin a specific version:
#
#   curl -sSfL https://raw.githubusercontent.com/SukramJ/go-zendure2mqtt/main/script/install.sh | sudo bash -s -- 1.2.3
#
# The wizard prompts read from /dev/tty so they work even when the
# script itself is being piped through stdin.

set -euo pipefail

# --- knobs ------------------------------------------------------------------

REPO="${REPO:-SukramJ/go-zendure2mqtt}"
PREFIX="${PREFIX:-/opt/go-zendure2mqtt}"
CONFIG_DIR="${CONFIG_DIR:-/etc/go-zendure2mqtt}"
CONFIG_FILE="${CONFIG_FILE:-${CONFIG_DIR}/config.yaml}"
BIN_LINK_DIR="${BIN_LINK_DIR:-/usr/local/bin}"
SERVICE_USER="${SERVICE_USER:-zendure}"
SERVICE_GROUP="${SERVICE_GROUP:-zendure}"
SERVICE_NAME="${SERVICE_NAME:-go-zendure2mqtt}"
SYSTEMD_UNIT="/etc/systemd/system/${SERVICE_NAME}.service"
# What the daemon writes: the diagnostic reports and the evcc battery mode.
# systemd creates this directory for the service user.
STATE_DIR="/var/lib/${SERVICE_NAME}"

VERSION="${1:-}"
ASSUME_YES="${ASSUME_YES:-0}"

# --- ansi helpers -----------------------------------------------------------

if [ -t 1 ]; then
	BOLD=$(printf '\033[1m'); DIM=$(printf '\033[2m')
	RED=$(printf '\033[31m'); GREEN=$(printf '\033[32m')
	YELLOW=$(printf '\033[33m'); CYAN=$(printf '\033[36m'); RESET=$(printf '\033[0m')
else
	BOLD=""; DIM=""; RED=""; GREEN=""; YELLOW=""; CYAN=""; RESET=""
fi

info()  { printf '%s==>%s %s\n'      "${CYAN}${BOLD}" "${RESET}" "$*"; }
ok()    { printf '%s  ✓%s %s\n'      "${GREEN}"     "${RESET}" "$*"; }
warn()  { printf '%s  ! %s%s\n'      "${YELLOW}"    "$*" "${RESET}" >&2; }
die()   { printf '%s  ✗ %s%s\n'      "${RED}${BOLD}" "$*" "${RESET}" >&2; exit 1; }

# --- interactive prompts ----------------------------------------------------

# read-from-tty so curl|bash still gets keystrokes; falls back to stdin
# when no tty is attached (CI dry-runs).
TTY=/dev/tty
[ -r "$TTY" ] || TTY=/dev/stdin

# The answer goes to stdout, so the question never may: without a terminal it
# goes to stderr.
prompt() {
	local question="$1" default="${2:-}" answer
	if [ -n "$default" ]; then
		printf '%s%s%s [%s]: ' "${BOLD}" "$question" "${RESET}" "$default" > /dev/tty 2>/dev/null \
			|| printf '%s [%s]: ' "$question" "$default" >&2
	else
		printf '%s%s%s: ' "${BOLD}" "$question" "${RESET}" > /dev/tty 2>/dev/null \
			|| printf '%s: ' "$question" >&2
	fi
	IFS= read -r answer <"$TTY" || answer=""
	[ -n "$answer" ] || answer="$default"
	printf '%s' "$answer"
}

prompt_yn() {
	local question="$1" default="${2:-n}" answer
	local hint="[y/N]"; [ "$default" = "y" ] && hint="[Y/n]"
	answer="$(prompt "$question $hint" "$default")"
	case "$answer" in
		[yY]|[yY][eE][sS]) return 0 ;;
		*) return 1 ;;
	esac
}

# --- release download --------------------------------------------------------
#
# A release tag starts with a 'v' (v1.0.0), the names of its files carry the
# version without it (go-zendure2mqtt-1.0.0-linux-amd64.tar.gz). TAG belongs in
# the address, VERSION in the file names.

resolve_latest_tag() {
	# Use the unauthenticated GitHub API. 60 req/hour/IP is plenty for
	# a one-shot installer; the rate limit only matters if a user is
	# spamming the script.
	local url="https://api.github.com/repos/${REPO}/releases/latest"
	local tag
	tag=$(curl -sSfL "$url" | awk -F'"' '/"tag_name":/ && !seen {print $4; seen = 1}')
	[ -n "$tag" ] || die "could not resolve latest release from $url"
	printf '%s' "$tag"
}

# fetch_release_assets TAG ARCHIVE DIR downloads the archive and the checksum
# list of a release into DIR.
fetch_release_assets() {
	local base="https://github.com/${REPO}/releases/download/$1" file
	for file in "$2" SHA256SUMS; do
		curl -sSfL --retry 3 -o "$3/${file}" "${base}/${file}" \
			|| die "download failed: ${base}/${file}"
	done
}

# --- config file ------------------------------------------------------------

# yaml_string VALUE prints VALUE as a double-quoted YAML scalar.
yaml_string() {
	printf '"%s"' "$(printf '%s' "$1" | sed 's/[\\"]/\\&/g')"
}

# ask_config sets the variables render_config puts into the template. An
# answer may stay empty: the daemon then starts and waits for its
# configuration, so the wizard only says what is missing.
ask_config() {
	local sn host name
	CONNECTION=""
	DEVICES=""
	CLOUD_APP_TOKEN=""
	while [ -z "$CONNECTION" ]; do
		case "$(prompt "Connection: 'local' (units on the LAN) or 'cloud' (Zendure account)" 'local')" in
			[lL][oO][cC][aA][lL]) CONNECTION=local ;;
			[cC][lL][oO][uU][dD]) CONNECTION=cloud ;;
			*) warn "please answer local or cloud" ;;
		esac
	done

	if [ "$CONNECTION" = cloud ]; then
		CLOUD_APP_TOKEN="$(prompt 'Cloud app token (from the Zendure app)')"
		[ -n "$CLOUD_APP_TOKEN" ] || warn "no token given — set CLOUD_APP_TOKEN in ${CONFIG_FILE}"
	else
		while :; do
			sn="$(prompt 'Serial number of a unit (empty to go on)')"
			[ -n "$sn" ] || break
			host="$(prompt "IP address or host name of ${sn}")"
			if [ -z "$host" ]; then
				warn "${sn} left out: it needs an address"
				continue
			fi
			name="$(prompt 'Name in Home Assistant (optional)')"
			DEVICES="${DEVICES}
  - SN: $(yaml_string "$sn")
    HOST: $(yaml_string "$host")"
			[ -z "$name" ] || DEVICES="${DEVICES}
    DEVICE_NAME: $(yaml_string "$name")"
		done
		[ -n "$DEVICES" ] || warn "no unit given — add it to LOCAL_DEVICES in ${CONFIG_FILE}"
	fi

	MQTT_SERVER="$(prompt 'MQTT broker host' 'localhost')"
	if prompt_yn 'Enable Home Assistant auto-discovery?' y; then
		HASS_ENABLE=true
	else
		HASS_ENABLE=false
	fi
}

# render_config TEMPLATE prints the template with the answers of ask_config in
# it. The template's example unit goes in every case, so that the daemon does
# not poll an address nobody entered. The values travel in the environment,
# because awk -v would interpret backslashes in them.
render_config() {
	ANSWER_CONNECTION="$CONNECTION" \
	ANSWER_DEVICES="${DEVICES:- []}" \
	ANSWER_TOKEN="$(yaml_string "$CLOUD_APP_TOKEN")" \
	ANSWER_MQTT="$(yaml_string "$MQTT_SERVER")" \
	ANSWER_HASS="$HASS_ENABLE" \
	awk '
		in_devices && /^[ \t]/ { next }
		{ in_devices = 0 }
		/^CONNECTION:/      { print "CONNECTION: "      ENVIRON["ANSWER_CONNECTION"]; next }
		/^LOCAL_DEVICES:/   { print "LOCAL_DEVICES:"    ENVIRON["ANSWER_DEVICES"]; in_devices = 1; next }
		/^CLOUD_APP_TOKEN:/ { print "CLOUD_APP_TOKEN: " ENVIRON["ANSWER_TOKEN"]; next }
		/^MQTT_SERVER:/     { print "MQTT_SERVER: "     ENVIRON["ANSWER_MQTT"]; next }
		/^HASS_ENABLE:/     { print "HASS_ENABLE: "     ENVIRON["ANSWER_HASS"]; next }
		{ print }
	' "$1"
}

# --- systemd unit ------------------------------------------------------------

# render_unit prints the unit. It names the catalog's full path, because
# systemd starts a service in the root directory. The user has no home
# directory, and ProtectHome would hide it, so XDG_STATE_HOME points the
# daemon's default path at the state directory. The MQTT restart is a clean
# exit, after which only Restart=always starts the daemon again;
# ZENDURE_SUPERVISED tells the daemon so.
render_unit() {
	cat <<EOF
# Generated by go-zendure2mqtt install.sh ${VERSION}
# Re-running the installer rewrites this file; keep changes of your own in a
# drop-in (systemctl edit ${SERVICE_NAME}).

[Unit]
Description=Zendure to MQTT bridge (${SERVICE_NAME})
Documentation=https://github.com/${REPO}
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=${SERVICE_USER}
Group=${SERVICE_GROUP}
ExecStart=${PREFIX}/zendure2mqtt --config ${CONFIG_FILE} --catalog ${PREFIX}/zendure.yaml
StateDirectory=${SERVICE_NAME}
StateDirectoryMode=0700
Environment=XDG_STATE_HOME=${STATE_DIR}
Environment=ZENDURE_SUPERVISED=1
Restart=always
RestartSec=5
TimeoutStopSec=10

# Hardening — the daemon only needs outbound TCP to the units or the Zendure
# cloud and to the broker, so everything else is closed off.
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
ProtectClock=yes
LockPersonality=yes
RestrictRealtime=yes
RestrictSUIDSGID=yes
SystemCallArchitectures=native
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6
CapabilityBoundingSet=
AmbientCapabilities=

[Install]
WantedBy=multi-user.target
EOF
}

# Sourced, as the test does, the file only defines its functions. In
# "curl … | bash" BASH_SOURCE is empty, and the installation runs.
if [ "${BASH_SOURCE[0]:-$0}" != "$0" ]; then
	return 0
fi

# --- preconditions ----------------------------------------------------------

[ "$(id -u)" -eq 0 ] || die "run as root (use sudo)"
[ "$(uname -s)" = "Linux" ] || die "this installer only supports Linux"
command -v systemctl >/dev/null || die "systemctl not found — this installer requires systemd"

for tool in curl tar awk sha256sum install useradd; do
	command -v "$tool" >/dev/null || die "required tool missing: $tool"
done

# Architecture mapping — only ship the targets we cross-compile in the
# release pipeline. Bail out on anything else with a clear message so
# the user knows to build from source.
case "$(uname -m)" in
	x86_64|amd64) ARCH=amd64 ;;
	aarch64|arm64) ARCH=arm64 ;;
	*) die "unsupported architecture: $(uname -m) (need x86_64 or aarch64)" ;;
esac

# --- version -----------------------------------------------------------------

if [ -z "$VERSION" ]; then
	info "resolving latest release from github.com/${REPO}"
	TAG="$(resolve_latest_tag)"
	VERSION="${TAG#v}"
	ok "latest is ${BOLD}${VERSION}${RESET}"
else
	VERSION="${VERSION#v}"
	TAG="v${VERSION}"
	ok "installing requested version ${BOLD}${VERSION}${RESET}"
fi

ARCHIVE="go-zendure2mqtt-${VERSION}-linux-${ARCH}.tar.gz"

# --- download + verify ------------------------------------------------------

WORK="$(mktemp -d -t go-zendure2mqtt-install.XXXXXX)"
trap 'rm -rf "$WORK"' EXIT

info "downloading ${ARCHIVE}"
fetch_release_assets "$TAG" "$ARCHIVE" "$WORK"

info "verifying SHA-256"
(
	cd "$WORK"
	# Only verify our specific archive — SHA256SUMS lists every arch.
	grep " ${ARCHIVE}\$" SHA256SUMS \
		| sha256sum --check --strict --status \
		|| { echo "checksum mismatch for ${ARCHIVE}" >&2; exit 1; }
)
ok "checksum OK"

info "extracting"
tar -xzf "${WORK}/${ARCHIVE}" -C "$WORK"
STAGE="${WORK}/go-zendure2mqtt-${VERSION}-linux-${ARCH}"
[ -x "${STAGE}/zendure2mqtt" ] || die "extracted tree is missing zendure2mqtt binary"

# --- service user -----------------------------------------------------------

if id -u "$SERVICE_USER" >/dev/null 2>&1; then
	ok "service user '${SERVICE_USER}' already exists"
else
	info "creating system user '${SERVICE_USER}'"
	useradd --system --no-create-home --shell /usr/sbin/nologin \
		--user-group --comment "go-zendure2mqtt daemon" "$SERVICE_USER"
	ok "user '${SERVICE_USER}' created"
fi

# --- install binaries + assets ---------------------------------------------

if [ -d "$PREFIX" ]; then
	BACKUP="${PREFIX}.bak.$(date -u +%Y%m%d%H%M%S)"
	warn "${PREFIX} exists — moving to ${BACKUP}"
	mv "$PREFIX" "$BACKUP"
fi
info "installing to ${PREFIX}"
install -d -m 0755 -o root -g root "$PREFIX"
install -m 0755 -o root -g root "${STAGE}/zendure2mqtt"          "${PREFIX}/zendure2mqtt"
install -m 0755 -o root -g root "${STAGE}/zendure2mqtt-util"     "${PREFIX}/zendure2mqtt-util"
install -m 0644 -o root -g root "${STAGE}/zendure.yaml" "${PREFIX}/zendure.yaml"
install -m 0644 -o root -g root "${STAGE}/config-template.yaml" "${PREFIX}/config-template.yaml"
install -m 0644 -o root -g root "${STAGE}/README.md"           "${PREFIX}/README.md"
install -m 0644 -o root -g root "${STAGE}/LICENSE"            "${PREFIX}/LICENSE"
install -m 0644 -o root -g root "${STAGE}/changelog.md"       "${PREFIX}/changelog.md"
# The notices page and the licence texts it links, where the archive has them.
if [ -f "${STAGE}/THIRD-PARTY-NOTICES.md" ]; then
	install -m 0644 -o root -g root "${STAGE}/THIRD-PARTY-NOTICES.md" "${PREFIX}/THIRD-PARTY-NOTICES.md"
	install -d -m 0755 -o root -g root "${PREFIX}/licenses"
	install -m 0644 -o root -g root "${STAGE}"/licenses/* "${PREFIX}/licenses/"
fi
ok "binaries + assets installed"

# Symlinks for PATH convenience — zendure2mqtt-util in particular is more
# useful when it's just a `zendure2mqtt-util` away.
ln -sf "${PREFIX}/zendure2mqtt"      "${BIN_LINK_DIR}/zendure2mqtt"
ln -sf "${PREFIX}/zendure2mqtt-util" "${BIN_LINK_DIR}/zendure2mqtt-util"
ok "symlinks in ${BIN_LINK_DIR}"

# --- config wizard ----------------------------------------------------------

install -d -m 0755 -o root -g root "$CONFIG_DIR"

if [ -f "$CONFIG_FILE" ]; then
	ok "config already present at ${CONFIG_FILE} — leaving it untouched"
else
	info "no config at ${CONFIG_FILE} — running first-time wizard"
	printf '\n%s%sFill in the fields that have no sensible default.%s\n' \
		"${DIM}" "" "${RESET}" > /dev/tty 2>/dev/null || true
	printf '%s%sEverything else is taken from the template and can be edited later.%s\n\n' \
		"${DIM}" "" "${RESET}" > /dev/tty 2>/dev/null || true

	ask_config
	tmp_cfg="$(mktemp)"
	render_config "${STAGE}/config-template.yaml" > "$tmp_cfg"

	install -m 0640 -o root -g "$SERVICE_GROUP" "$tmp_cfg" "$CONFIG_FILE"
	rm -f "$tmp_cfg"
	ok "wrote ${CONFIG_FILE} (mode 0640, group ${SERVICE_GROUP})"
fi

# --- systemd unit -----------------------------------------------------------

info "writing systemd unit ${SYSTEMD_UNIT}"
render_unit > "$SYSTEMD_UNIT"
chmod 0644 "$SYSTEMD_UNIT"
ok "unit installed"

systemctl daemon-reload
systemctl enable "${SERVICE_NAME}" >/dev/null
ok "service enabled"

# If a previous version was running, restart to pick up the new
# binary. On a fresh install, just start.
if systemctl is-active --quiet "${SERVICE_NAME}"; then
	info "restarting ${SERVICE_NAME}"
	systemctl restart "${SERVICE_NAME}"
else
	info "starting ${SERVICE_NAME}"
	systemctl start "${SERVICE_NAME}"
fi

# Give the daemon a moment to either come up or die loudly.
sleep 2

if systemctl is-active --quiet "${SERVICE_NAME}"; then
	ok "${SERVICE_NAME} is running"
else
	warn "${SERVICE_NAME} did not stay up — see: journalctl -u ${SERVICE_NAME} -n 50"
	systemctl status --no-pager "${SERVICE_NAME}" || true
	exit 1
fi

# --- done -------------------------------------------------------------------

cat <<EOF

${GREEN}${BOLD}install complete${RESET} — go-zendure2mqtt ${VERSION} (linux/${ARCH})

  binaries     ${PREFIX}/{zendure2mqtt,zendure2mqtt-util}
  symlinks     ${BIN_LINK_DIR}/{zendure2mqtt,zendure2mqtt-util}
  config       ${CONFIG_FILE}
  state        ${STATE_DIR}
  unit         ${SYSTEMD_UNIT}
  service user ${SERVICE_USER}

useful commands:
  systemctl status   ${SERVICE_NAME}
  journalctl -u      ${SERVICE_NAME} -f
  zendure2mqtt-util                              # diagnostic CLI
  sudo nano ${CONFIG_FILE}                      # edit MQTT credentials, intervals, …
  sudo systemctl restart ${SERVICE_NAME}        # after editing config
EOF
