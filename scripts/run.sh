#!/bin/bash
set -euo pipefail

usage() {
    printf 'Usage: %s [--local|--cloud]\n' "$0"
    printf 'Without arguments, start locally. Use --cloud to create a Yandex Cloud VM.\n'
}

mode=${1:---local}
case "$mode" in
    --help|-h) usage; exit 0 ;;
    --local|--cloud) [[ $# -le 1 ]] || { usage >&2; exit 2; } ;;
    *) usage >&2; exit 2 ;;
esac

project_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
source "$project_dir/scripts/config.sh"
load_environment "$project_dir"
require_commands docker curl

app_image=${APP_IMAGE-itmo-prices:local}
postgres_image=${POSTGRES_IMAGE-postgres:15}
prefix=${DOCKER_NAME_PREFIX-itmo-prices}
network=$prefix
app_container=$prefix-api
db_container=$prefix-db
db_volume=$prefix-data
bind_host=${DOCKER_BIND_HOST-127.0.0.1}
http_port=${HTTP_PORT-8080}
db_port=${POSTGRES_PORT-5432}
db_user=${POSTGRES_USER-validator}
db_name=${POSTGRES_DB-project-sem-1}
db_password=${POSTGRES_PASSWORD-val1dat0r}
retries=${DEPLOY_RETRIES-30}
retry_delay=${DEPLOY_RETRY_DELAY-2}
probe_timeout=${DEPLOY_PROBE_TIMEOUT-2}
command_timeout=${DEPLOY_COMMAND_TIMEOUT-300}
ssh_probe_timeout=${DEPLOY_SSH_PROBE_TIMEOUT-8}
ssh_command=()
ssh_target=

validate_number() {
    local key=$1 value=$2 max=$3
    [[ "$value" =~ ^[1-9][0-9]{0,8}$ && "$value" -le "$max" ]] ||
        fail "$key must be an integer between 1 and $max."
}

validate_number HTTP_PORT "$http_port" 65535
validate_number POSTGRES_PORT "$db_port" 65535
validate_number DEPLOY_RETRIES "$retries" 1000
validate_number DEPLOY_RETRY_DELAY "$retry_delay" 3600
validate_number DEPLOY_PROBE_TIMEOUT "$probe_timeout" 3600
validate_number DEPLOY_COMMAND_TIMEOUT "$command_timeout" 86400
validate_number DEPLOY_SSH_PROBE_TIMEOUT "$ssh_probe_timeout" 3600
[[ -n "$db_password" && "$db_password" != *$'\n'* && "$db_password" != *$'\r'* ]] ||
    fail "POSTGRES_PASSWORD must be a nonempty single line."
[[ "$db_user" =~ ^[a-zA-Z0-9_-]+$ && "$db_name" =~ ^[a-zA-Z0-9_-]+$ ]] ||
    fail "POSTGRES_USER and POSTGRES_DB may only contain letters, digits, underscores and hyphens."
[[ "$prefix" =~ ^[a-zA-Z0-9][a-zA-Z0-9._-]*$ && "$bind_host" =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ ]] ||
    fail "Invalid DOCKER_NAME_PREFIX or DOCKER_BIND_HOST."
docker image inspect "$app_image" >/dev/null || fail "Run scripts/prepare.sh to build $app_image."

docker_command() {
    if [[ -z "$ssh_target" ]]; then
        docker "$@"
        return
    fi
    local remote_command="sudo -n docker" argument
    for argument in "$@"; do
        printf -v remote_command '%s %q' "$remote_command" "$argument"
    done
    timeout "$command_timeout" "${ssh_command[@]}" "$ssh_target" "$remote_command"
}

database_environment() {
    printf 'POSTGRES_USER=%s\nPOSTGRES_DB=%s\nPOSTGRES_PASSWORD=%s\n' \
        "$db_user" "$db_name" "$db_password"
}

app_environment() {
    local key value
    [[ "$1" != *$'\n'* && "$1" != *$'\r'* ]] || fail "POSTGRES_HOST must be a single line."
    database_environment
    printf 'POSTGRES_HOST=%s\nPOSTGRES_PORT=%s\nHTTP_PORT=%s\n' "$1" "$db_port" "$http_port"
    for key in HTTP_HOST HTTP_READ_HEADER_TIMEOUT HTTP_READ_TIMEOUT HTTP_WRITE_TIMEOUT \
        HTTP_IDLE_TIMEOUT HTTP_REQUEST_TIMEOUT HTTP_SHUTDOWN_TIMEOUT POSTGRES_SSLMODE \
        POSTGRES_MAX_OPEN_CONNS POSTGRES_MAX_IDLE_CONNS POSTGRES_CONNECT_TIMEOUT \
        POSTGRES_STARTUP_TIMEOUT POSTGRES_CONN_MAX_LIFETIME POSTGRES_CONN_MAX_IDLE_TIME \
        IMPORT_MAX_BODY_BYTES IMPORT_MAX_ARCHIVE_BYTES IMPORT_MAX_EXPANDED_BYTES \
        IMPORT_MAX_ENTRIES IMPORT_MAX_RECORDS LOG_LEVEL LOG_FORMAT; do
        if [[ -v "$key" ]]; then
            value=${!key}
            [[ "$value" != *$'\n'* && "$value" != *$'\r'* ]] ||
                fail "$key must be a single line."
            printf '%s=%s\n' "$key" "$value"
        fi
    done
}

wait_for() {
    local description=$1 attempt
    shift
    for ((attempt = 1; attempt <= retries; attempt++)); do
        if "$@" >/dev/null 2>&1; then
            return
        fi
        if ((attempt < retries)); then
            sleep "$retry_delay"
        fi
    done
    fail "$description did not become ready."
}

probe_api() {
    curl --noproxy '*' --fail --silent --max-time "$probe_timeout" --output /dev/null \
        "http://$1:$http_port/api/v0/prices?start=0001-01-01&end=0001-01-01"
}

start_stack() {
    local mode=$1
    local -a db_ports=() app_ports=(--publish "$http_port:$http_port")
    if [[ "$mode" == local ]]; then
        db_ports=(--publish "$bind_host:$db_port:$db_port")
        app_ports=(--publish "$bind_host:$http_port:$http_port")
    fi
    if ! docker_command network inspect "$network" >/dev/null 2>&1; then
        docker_command network create "$network" >&2
    fi
    database_environment | docker_command run --detach --name "$db_container" \
        --network "$network" "${db_ports[@]}" --restart unless-stopped \
        --mount "type=volume,source=$db_volume,target=/var/lib/postgresql/data" \
        --env-file /dev/stdin "$postgres_image" postgres -p "$db_port" >&2
    wait_for PostgreSQL docker_command exec "$db_container" pg_isready -t "$probe_timeout" \
        -h 127.0.0.1 -p "$db_port" -U "$db_user" -d "$db_name"
    app_environment "$db_container" | docker_command run --detach --name "$app_container" \
        --network "$network" "${app_ports[@]}" --restart unless-stopped \
        --env-file /dev/stdin "$app_image" >&2
}

local_run() {
    local probe_host=$bind_host
    if [[ -n "${POSTGRES_HOST:-}" ]]; then
        # The original Linux CI job already runs PostgreSQL on the runner.
        app_environment "$POSTGRES_HOST" | docker_command run --detach --name "$app_container" \
            --network host --env-file /dev/stdin "$app_image" >&2
        probe_host=${HTTP_HOST:-127.0.0.1}
    else
        start_stack local
    fi
    case "$probe_host" in
        0.0.0.0) probe_host=127.0.0.1 ;;
        ::) probe_host='[::1]' ;;
        *:*) probe_host="[$probe_host]" ;;
    esac
    wait_for "Prices API at $probe_host:$http_port" probe_api "$probe_host"
    printf 'Prices API is ready at http://%s:%s.\n' "$probe_host" "$http_port" >&2
}

cloud_run() (
    require_commands yc jq ssh timeout
    local key
    for key in YC_FOLDER_ID YC_ZONE YC_SUBNET_ID YC_SECURITY_GROUP_ID YC_IMAGE_ID SSH_PUBLIC_KEY SSH_PRIVATE_KEY; do
        [[ -n "${!key:-}" ]] || fail "Set $key for cloud deployment."
    done
    [[ -r "$SSH_PUBLIC_KEY" && -r "$SSH_PRIVATE_KEY" ]] || fail "SSH key files must be readable."
    [[ "$(docker image inspect --format '{{.Os}}/{{.Architecture}}' "$app_image")" == linux/amd64 ]] ||
        fail "Build $app_image for linux/amd64 before deploying."

    local vm_name=${YC_VM_NAME-itmo-prices} vm_json vm_id vm_ip
    local vm_memory=${YC_VM_MEMORY_GB-2} vm_cores=${YC_VM_CORES-2} vm_disk=${YC_VM_DISK_GB-20}
    local ssh_user=${SSH_USER-yc-user} ssh_port=${SSH_PORT-22} ssh_connect=${SSH_CONNECT_TIMEOUT-5}
    local ssh_alive=${SSH_SERVER_ALIVE_INTERVAL-10} ssh_checks=${SSH_SERVER_ALIVE_COUNT_MAX-3}
    validate_number YC_VM_MEMORY_GB "$vm_memory" 4096
    validate_number YC_VM_CORES "$vm_cores" 512
    validate_number YC_VM_DISK_GB "$vm_disk" 32768
    validate_number SSH_PORT "$ssh_port" 65535
    validate_number SSH_CONNECT_TIMEOUT "$ssh_connect" 3600
    validate_number SSH_SERVER_ALIVE_INTERVAL "$ssh_alive" 3600
    validate_number SSH_SERVER_ALIVE_COUNT_MAX "$ssh_checks" 100
    [[ "$ssh_user" =~ ^[a-z_][a-z0-9_-]*$ ]] || fail "Invalid SSH_USER."

    local local_dir known_hosts
    local_dir=$(mktemp -d)
    trap 'rm -f -- "$local_dir/known_hosts" "$local_dir/user-data"; rmdir -- "$local_dir"' EXIT
    if [[ -n "${SSH_KNOWN_HOSTS:-}" ]]; then
        [[ -r "$SSH_KNOWN_HOSTS" ]] || fail "SSH_KNOWN_HOSTS must name a readable file."
        known_hosts=$SSH_KNOWN_HOSTS
        ssh_command=(ssh -o StrictHostKeyChecking=yes)
    else
        known_hosts=$local_dir/known_hosts
        ssh_command=(ssh -o StrictHostKeyChecking=accept-new)
    fi
    ssh_command+=(-i "$SSH_PRIVATE_KEY" -p "$ssh_port" -o BatchMode=yes -o IdentitiesOnly=yes
        -o "UserKnownHostsFile=$known_hosts" -o "ConnectTimeout=$ssh_connect"
        -o "ServerAliveInterval=$ssh_alive" -o "ServerAliveCountMax=$ssh_checks")

    local -a cloud_options=() ssh_options=(--ssh-key "$SSH_PUBLIC_KEY")
    if [[ -n "${YC_CLOUD_ID:-}" ]]; then
        cloud_options+=(--cloud-id "$YC_CLOUD_ID")
    fi
    if [[ -n "${YC_VM_PLATFORM:-}" ]]; then
        cloud_options+=(--platform "$YC_VM_PLATFORM")
    fi
    if [[ "$ssh_user" != yc-user ]]; then
        local key_type key_data key_comment
        read -r key_type key_data key_comment < "$SSH_PUBLIC_KEY"
        [[ "$key_type" =~ ^[a-zA-Z0-9@._+-]+$ && "$key_data" =~ ^[A-Za-z0-9+/]+=*$ ]] ||
            fail "SSH_PUBLIC_KEY must contain an OpenSSH public key."
        printf '#cloud-config\nssh_pwauth: false\nusers:\n  - name: %s\n    shell: /bin/bash\n    sudo: "ALL=(ALL) NOPASSWD:ALL"\n    ssh_authorized_keys:\n      - "%s %s"\n' \
            "$ssh_user" "$key_type" "$key_data" > "$local_dir/user-data"
        ssh_options=(--metadata-from-file "user-data=$local_dir/user-data")
    fi

    printf 'Creating Yandex Cloud VM %s.\n' "$vm_name" >&2
    vm_json=$(yc compute instance create --name "$vm_name" --folder-id "$YC_FOLDER_ID" \
        --zone "$YC_ZONE" --memory "$vm_memory" --cores "$vm_cores" \
        --network-interface "subnet-id=$YC_SUBNET_ID,nat-ip-version=ipv4,security-group-ids=$YC_SECURITY_GROUP_ID" \
        --create-boot-disk "image-id=$YC_IMAGE_ID,size=$vm_disk,type=${YC_VM_DISK_TYPE-network-hdd},auto-delete=true" \
        "${cloud_options[@]}" "${ssh_options[@]}" --timeout "${YC_API_TIMEOUT-5m}" --format json) ||
        fail "Could not create VM $vm_name."
    vm_id=$(jq -er '.id | select(type == "string" and length > 0)' <<<"$vm_json") ||
        fail "VM ID missing for $vm_name. Check the cloud console."
    printf 'Created VM %s (ID %s).\n' "$vm_name" "$vm_id" >&2
    vm_ip=$(jq -er '.network_interfaces[0].primary_v4_address.one_to_one_nat.address | select(type == "string")' <<<"$vm_json") ||
        fail "Public IP missing for VM $vm_id."
    [[ "$vm_ip" =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ ]] || fail "Invalid IPv4 address for VM $vm_id."
    ssh_target=$ssh_user@$vm_ip

    wait_for "SSH and Docker on VM $vm_id" timeout "$ssh_probe_timeout" "${ssh_command[@]}" "$ssh_target" sudo -n docker info
    docker image save "$app_image" | docker_command image load >&2
    start_stack cloud
    wait_for "Prices API on VM $vm_id" probe_api "$vm_ip"
    printf '%s\n' "$vm_ip"
)

if [[ "$mode" == --cloud ]]; then
    cloud_run
else
    local_run
fi
