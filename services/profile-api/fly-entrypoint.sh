#!/bin/sh
set -eu

: "${PROFILE_API_TOKEN:?Set PROFILE_API_TOKEN as a Fly secret}"

mkdir -p /data/chromium /data/profile-api /run/profile-api /var/log/supervisor \
  /tmp/nginx/client_body_temp /tmp/nginx/proxy_temp /tmp/nginx/fastcgi_temp \
  /tmp/nginx/uwsgi_temp /tmp/nginx/scgi_temp
chown -R node:node /data/chromium
chown -R profileapi:profileapi /data/profile-api /run/profile-api
chown -R node:node /tmp/nginx
umask 077

printf '%s' "$PROFILE_API_TOKEN" > /run/profile-api/token
chown profileapi:profileapi /run/profile-api/token
chmod 0640 /run/profile-api/token
unset PROFILE_API_TOKEN BROWSER_ACCESS_USERNAME BROWSER_ACCESS_PASSWORD

exec /usr/bin/supervisord -n -c /etc/supervisor/conf.d/profile-api.conf
