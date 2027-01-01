#!/usr/bin/with-contenv bashio
# SPDX-License-Identifier: MIT
# Copyright (C) 2026 The go-zendure2mqtt Authors.
# Home Assistant add-on entrypoint for go-zendure2mqtt.
#
# Reads the user's add-on options (/data/options.json) via bashio, maps the
# scalar options onto the daemon's ZENDURE_* environment variables, writes the
# LOCAL_DEVICES list (which the env-override path cannot carry) to a generated
# config file on /data, and finally exec's the binary so it becomes PID 1 and
# receives signals directly.
set -e

bashio::log.info "Starting go-zendure2mqtt add-on..."

# --- Transport ---
ZENDURE_CONNECTION="$(bashio::config 'connection')"
export ZENDURE_CONNECTION
ZENDURE_REFRESH="$(bashio::config 'refresh')"
export ZENDURE_REFRESH
ZENDURE_CLOUD_APP_TOKEN="$(bashio::config 'cloud_app_token')"
export ZENDURE_CLOUD_APP_TOKEN
ZENDURE_CLOUD_TLS_VERIFY="$(bashio::config 'cloud_tls_verify')"
export ZENDURE_CLOUD_TLS_VERIFY

# --- MQTT ---
# Zero-config: when mqtt_server is left empty, borrow the broker the Supervisor
# already knows about (the HA MQTT integration / core-mosquitto add-on). An
# explicit mqtt_server always wins.
# Until the service is offered the add-on waits.
if bashio::config.has_value 'mqtt_server'; then
  ZENDURE_MQTT_SERVER="$(bashio::config 'mqtt_server')"
  export ZENDURE_MQTT_SERVER
  ZENDURE_MQTT_PORT="$(bashio::config 'mqtt_port')"
  export ZENDURE_MQTT_PORT
  ZENDURE_MQTT_LOGIN="$(bashio::config 'mqtt_login')"
  export ZENDURE_MQTT_LOGIN
  ZENDURE_MQTT_PASSWORD="$(bashio::config 'mqtt_password')"
  export ZENDURE_MQTT_PASSWORD
  ZENDURE_MQTT_TLS="$(bashio::config 'mqtt_tls')"
  export ZENDURE_MQTT_TLS
  if bashio::config.true 'mqtt_tls' && [ "${ZENDURE_MQTT_PORT}" = "1883" ]; then
    bashio::log.warning "mqtt_tls is on but mqtt_port is 1883, the plaintext MQTT port; TLS brokers usually listen on 8883."
  fi
else
  # After a power cut this add-on can start before the broker's.
  waited=0
  until bashio::services.available 'mqtt'; do
    if [ $((waited % 60)) -eq 0 ]; then
      bashio::log.warning "mqtt_server is empty and Home Assistant offers no MQTT service yet; waiting for it. For a broker of your own set mqtt_server."
    fi
    waited=$((waited + 5))
    sleep 5
  done
  bashio::log.info "mqtt_server empty; using the Home Assistant MQTT service."
  ZENDURE_MQTT_SERVER="$(bashio::services 'mqtt' 'host')"
  export ZENDURE_MQTT_SERVER
  ZENDURE_MQTT_PORT="$(bashio::services 'mqtt' 'port')"
  export ZENDURE_MQTT_PORT
  ZENDURE_MQTT_LOGIN="$(bashio::services 'mqtt' 'username')"
  export ZENDURE_MQTT_LOGIN
  ZENDURE_MQTT_PASSWORD="$(bashio::services 'mqtt' 'password')"
  export ZENDURE_MQTT_PASSWORD
  # The service states whether its port speaks TLS; follow it, so the port
  # it hands over is never dialed with the wrong protocol.
  if [ "$(bashio::services 'mqtt' 'ssl')" = "true" ]; then
    export ZENDURE_MQTT_TLS="true"
  else
    export ZENDURE_MQTT_TLS="false"
  fi
fi
# CA bundle and the verification opt-out apply to whichever broker was chosen
# above. The daemon refuses the two together, warns when either is set while
# TLS is off, and stops when the CA file cannot be used.
if bashio::config.has_value 'mqtt_tls_ca'; then
  ZENDURE_MQTT_TLS_CA="$(bashio::config 'mqtt_tls_ca')"
  export ZENDURE_MQTT_TLS_CA
fi
ZENDURE_MQTT_TLS_INSECURE="$(bashio::config 'mqtt_tls_insecure')"
export ZENDURE_MQTT_TLS_INSECURE
# An empty mqtt_topic leaves MQTT_TOPIC unset: the daemon then publishes under
# its default name (zendure) and keeps the Home Assistant identities on the
# pre-0.10.0 root (zendure2mqtt). A stored value — every install before 0.10.0
# had zendure2mqtt saved — is passed through verbatim.
if bashio::config.has_value 'mqtt_topic'; then
  ZENDURE_MQTT_TOPIC="$(bashio::config 'mqtt_topic')"
  export ZENDURE_MQTT_TOPIC
fi
ZENDURE_MQTT_MAINTENANCE="$(bashio::config 'mqtt_maintenance')"
export ZENDURE_MQTT_MAINTENANCE
ZENDURE_MQTT_STATS_INTERVAL="$(bashio::config 'mqtt_stats_interval')"
export ZENDURE_MQTT_STATS_INTERVAL
# The Supervisor does not restart an add-on that exits cleanly, so the
# maintenance restart would be a stop. /.dockerenv would otherwise make the
# daemon believe it is supervised; restart the add-on from Home Assistant.
export ZENDURE_SUPERVISED=0

# Diagnostic reports (/data/diagreports) and the evcc battery mode survive a
# restart in the add-on's own volume.
export ZENDURE_DATA_DIR=/data

# --- Home Assistant discovery ---
ZENDURE_HASS_ENABLE="$(bashio::config 'hass_enable')"
export ZENDURE_HASS_ENABLE
if bashio::config.has_value 'hass_birth_topic'; then
  ZENDURE_HASS_BIRTH_TOPIC="$(bashio::config 'hass_birth_topic')"
  export ZENDURE_HASS_BIRTH_TOPIC
fi

# --- Virtual charge/discharge switches ---
ZENDURE_CHARGE_ACTIVE_VALUE="$(bashio::config 'charge_active_value')"
export ZENDURE_CHARGE_ACTIVE_VALUE
ZENDURE_DISCHARGE_ACTIVE_VALUE="$(bashio::config 'discharge_active_value')"
export ZENDURE_DISCHARGE_ACTIVE_VALUE

# --- evcc (docs/evcc.md) ---
ZENDURE_EVCC_ENABLE="$(bashio::config 'evcc_enable')"
export ZENDURE_EVCC_ENABLE
ZENDURE_EVCC_BATTERYMODE_TIMEOUT="$(bashio::config 'evcc_batterymode_timeout')"
export ZENDURE_EVCC_BATTERYMODE_TIMEOUT

# --- Misc ---
ZENDURE_LANGUAGE="$(bashio::config 'language')"
export ZENDURE_LANGUAGE
ZENDURE_DEBUG="$(bashio::config 'debug')"
export ZENDURE_DEBUG

# --- Diagnostic web UI / Ingress ---
# Bind to all interfaces on 8080 so the Supervisor's Ingress proxy can reach
# the UI (the daemon's 127.0.0.1 default is unreachable from the proxy).
ZENDURE_WEB_ENABLE="$(bashio::config 'web_enable')"
export ZENDURE_WEB_ENABLE
export ZENDURE_WEB_BIND="0.0.0.0:8080"
# Ingress connects from the Supervisor's address and passes on the name Home
# Assistant is opened by, so the page answers any name from there.
export ZENDURE_WEB_TRUSTED_PROXIES="172.30.32.2/32"
if bashio::config.has_value 'web_user'; then
  ZENDURE_WEB_USER="$(bashio::config 'web_user')"
  export ZENDURE_WEB_USER
fi
# Without a password the page serves Ingress only, also when a host port is
# mapped. The daemon refuses a user without a password and the reverse.
if bashio::config.has_value 'web_password'; then
  ZENDURE_WEB_PASSWORD="$(bashio::config 'web_password')"
  export ZENDURE_WEB_PASSWORD
else
  export ZENDURE_WEB_ALLOWED_PEERS="172.30.32.2/32"
fi

# --- LOCAL_DEVICES (a list — env overrides only carry scalars) ---
# Write a generated config file holding just the device list; the scalar
# ZENDURE_* env vars above are merged on top by the loader.
CONFIG="/data/config.yaml"
devices="LOCAL_DEVICES: []"
if bashio::config.has_value 'local_devices' && [ -n "$(bashio::config 'local_devices|keys')" ]; then
  devices="LOCAL_DEVICES:"
  for i in $(bashio::config 'local_devices|keys'); do
    sn="$(bashio::config "local_devices[${i}].sn")"
    host="$(bashio::config "local_devices[${i}].host")"
    device_name="$(bashio::config "local_devices[${i}].device_name")"
    model="$(bashio::config "local_devices[${i}].model")"
    devices="${devices}
  - SN: \"${sn}\"
    HOST: \"${host}\""
    if [ -n "${device_name}" ] && [ "${device_name}" != "null" ]; then
      devices="${devices}
    DEVICE_NAME: \"${device_name}\""
    fi
    if [ -n "${model}" ] && [ "${model}" != "null" ]; then
      devices="${devices}
    MODEL: \"${model}\""
    fi
  done
fi
# Written only when it changes, and beside the old one: on a full disk the
# add-on goes on with the list it has.
if [ "$(cat "${CONFIG}" 2>/dev/null)" != "${devices}" ]; then
  if printf '%s\n' "${devices}" > "${CONFIG}.new" && mv "${CONFIG}.new" "${CONFIG}"; then
    :
  else
    rm -f "${CONFIG}.new"
    bashio::log.error "The device list cannot be written to /data; is the disk full?"
    if [ ! -f "${CONFIG}" ]; then
      exit 1
    fi
    bashio::log.error "Starting with the device list of the last start."
  fi
fi

bashio::log.info "Configuration prepared; connection=${ZENDURE_CONNECTION}, MQTT ${ZENDURE_MQTT_SERVER}:${ZENDURE_MQTT_PORT} (tls=${ZENDURE_MQTT_TLS})."
bashio::log.info "Web UI bound to ${ZENDURE_WEB_BIND} (served via Ingress)."

# Hand off to the daemon (becomes PID 1). The catalog (zendure.yaml) is
# resolved from the WORKDIR (/app) set in the add-on Dockerfile.
exec /usr/bin/zendure2mqtt --config "${CONFIG}"
