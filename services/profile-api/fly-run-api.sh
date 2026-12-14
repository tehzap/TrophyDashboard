#!/bin/sh
set -eu

PROFILE_API_TOKEN=$(cat /run/profile-api/token)
export PROFILE_API_TOKEN
exec /usr/local/bin/profile-api
