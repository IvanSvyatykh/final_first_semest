#!/bin/bash

load_environment() {
    local file=${ENV_FILE:-$1/.env} line key line_number=0
    local -A settings=()
    if [[ ! -r "$file" ]]; then
        if [[ -n "${ENV_FILE:-}" || -e "$file" ]]; then
            printf 'Cannot read environment file: %s\n' "$file" >&2
            return 1
        fi
        return 0
    fi

    while IFS= read -r line || [[ -n "$line" ]]; do
        ((line_number += 1))
        line=${line%$'\r'}
        if [[ "$line" =~ ^[[:space:]]*(#|$) ]]; then
            continue
        fi
        if [[ ! "$line" =~ ^[[:space:]]*([A-Z_][A-Z0-9_]*)[[:space:]]*=(.*)$ ]]; then
            printf 'Expected KEY=value in %s at line %s.\n' "$file" "$line_number" >&2
            return 1
        fi
        key=${BASH_REMATCH[1]}
        case "$key" in
            APP_IMAGE|GO_BUILD_IMAGE|POSTGRES_*|HTTP_*|IMPORT_*|LOG_*|DOCKER_*|YC_*|SSH_*|DEPLOY_*)
                settings[$key]=${BASH_REMATCH[2]}
                ;;
        esac
    done < "$file"

    for key in "${!settings[@]}"; do
        if [[ ! -v "$key" ]]; then
            export "$key=${settings[$key]}"
        fi
    done
}

fail() {
    printf '%s\n' "$*" >&2
    exit 1
}

require_commands() {
    local tool
    for tool in "$@"; do
        command -v "$tool" >/dev/null || fail "Required command not found: $tool."
    done
}
