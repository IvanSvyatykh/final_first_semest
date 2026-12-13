#!/bin/bash
set -euo pipefail

project_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
source "$project_dir/scripts/config.sh"
load_environment "$project_dir"
require_commands docker

app_image=${APP_IMAGE-itmo-prices:local}
build_image=${GO_BUILD_IMAGE-golang:1.23.3-alpine}
http_port=${HTTP_PORT-8080}
[[ "$http_port" =~ ^[1-9][0-9]{0,4}$ && "$http_port" -le 65535 ]] ||
    fail "HTTP_PORT must be between 1 and 65535."

docker build --build-arg "GO_BUILD_IMAGE=$build_image" --build-arg "HTTP_PORT=$http_port" \
    --tag "$app_image" "$project_dir" || fail "Could not build Docker image $app_image."
