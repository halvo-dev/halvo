#!/usr/bin/env bash
# The recording stack of TASK-0617: both upstream panels, one Wings each,
# MariaDB and Redis. Everything runs in containers named compat-* on a
# network of its own; no port is published on the host, and each Wings uses
# the Docker daemon inside its own container, never the host's socket.
# The limits add up to less than 6 GB of memory and 2 CPUs.
#
#   stack.sh fetch    download and check the pinned release files
#   stack.sh verify   compare the panel images with the release archives
#   stack.sh up       start fresh panels (random keys, empty databases)
#   stack.sh record D record both panels, write the redacted fixtures to D
#   stack.sh down     remove every container, volume, network and secret
#   stack.sh purge    down, then remove the pulled images and all files
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=${COMPAT_ROOT:-/root/compat-0617}
run=$root/run
dl=$root/dl
net=compat-net
# shellcheck source=/dev/null
. "$here/versions.env"

fetch_one() { # url sha256 file
  [ -f "$dl/$3" ] || curl -fsSL -o "$dl/$3" "$1"
  echo "$2  $dl/$3" | sha256sum -c -
}

fetch() {
  mkdir -p "$dl"
  fetch_one "$PTERODACTYL_PANEL_ARCHIVE" "$PTERODACTYL_PANEL_SHA256" panel-pterodactyl.tar.gz
  fetch_one "$PELICAN_PANEL_ARCHIVE" "$PELICAN_PANEL_SHA256" panel-pelican.tar.gz
  fetch_one "$PTERODACTYL_WINGS" "$PTERODACTYL_WINGS_SHA256" wings-pterodactyl
  fetch_one "$PELICAN_WINGS" "$PELICAN_WINGS_SHA256" wings-pelican
  chmod 0755 "$dl"/wings-*
  local image
  for image in "$PTERODACTYL_PANEL_IMAGE" "$PELICAN_PANEL_IMAGE" "$MARIADB_IMAGE" "$REDIS_IMAGE" "$DIND_IMAGE"; do
    docker pull -q --platform linux/amd64 "$image"
  done
}

# Every PHP file of the release archive must be in the image unchanged.
verify_one() { # image archive directory
  docker run --rm --name "compat-verify-$3" --network none --memory 512m --cpus 1 --user 0 \
    --entrypoint sh -v "$dl/$2:/release.tar.gz:ro" "$1" -c '
      set -eu; mkdir /tmp/release; cd /tmp/release; tar xzf /release.tar.gz
      n=0; bad=0
      for f in $(find . -name "*.php" -type f); do
        n=$((n+1)); cmp -s "$f" "$0/$f" || { bad=$((bad+1)); echo "differs: $f"; }
      done
      echo "$n PHP files compared, $bad differ"; [ "$bad" = 0 ]' "$4"
}

verify() {
  verify_one "$PTERODACTYL_PANEL_IMAGE" panel-pterodactyl.tar.gz pterodactyl /app
  verify_one "$PELICAN_PANEL_IMAGE" panel-pelican.tar.gz pelican /var/www/html
}

rnd() { head -c 256 /dev/urandom | LC_ALL=C tr -dc 'a-zA-Z0-9' | head -c "$1"; }

secrets() {
  umask 077
  mkdir -p "$run"
  {
    echo "DB_ROOT=$(rnd 32)"
    echo "DB_PASSWORD=$(rnd 32)"
    echo "DB_HOST_PASSWORD=$(rnd 32)"
    echo "USER_PASSWORD=$(rnd 24)Aa1"
    echo "TOTP_SECRET=$(head -c 256 /dev/urandom | LC_ALL=C tr -dc 'A-Z2-7' | head -c 32)"
    echo "APP_KEY=base64:$(head -c 32 /dev/urandom | base64)"
    echo "HASHIDS_SALT=$(rnd 20)"
    echo "HOOK_TOKEN=$(rnd 32)"
    local kind
    for kind in APP APP_LIMITED APP_READ APP_IP CLIENT_ADMIN CLIENT_OWNER CLIENT_SUB CLIENT_TOTP CLIENT_IP CLIENT_BURST; do
      echo "KEY_$kind=$(rnd 43)"
    done
  } > "$run/secrets.env"
}

wait_for() { # description command...
  local what=$1 end=$((SECONDS + 180))
  shift
  while [ "$SECONDS" -lt "$end" ]; do
    "$@" >/dev/null 2>&1 && return 0
    sleep 1
  done
  echo "timeout: $what" >&2
  return 1
}

# The range for new allocations has one port, because both panels pick a
# random one.
panel() { # name image ip docker-run arguments...
  local name=$1 image=$2 ip=$3
  shift 3
  docker run -d --name "compat-panel-$name" --hostname "$name.example.com" \
    --network "$net" --ip "$ip" --network-alias "$name.example.com" \
    --memory 768m --cpus 0.8 --pids-limit 400 \
    -e APP_ENV=production -e APP_DEBUG=false -e APP_INSTALLED=true -e APP_TIMEZONE=UTC \
    -e "APP_URL=http://$name.example.com" -e "APP_KEY=$APP_KEY" -e "HASHIDS_SALT=$HASHIDS_SALT" \
    -e DB_HOST=db.example.com -e DB_PORT=3306 -e "DB_DATABASE=$name" \
    -e "DB_USERNAME=panel" -e "DB_PASSWORD=$DB_PASSWORD" \
    -e REDIS_HOST=redis.example.com -e "REDIS_PREFIX=${name}_" \
    -e CACHE_DRIVER=redis -e CACHE_STORE=redis -e SESSION_DRIVER=redis -e QUEUE_CONNECTION=redis -e LOG_CHANNEL=stderr \
    -e PTERODACTYL_CLIENT_ALLOCATIONS_ENABLED=true -e PTERODACTYL_CLIENT_ALLOCATIONS_RANGE_START=25600 \
    -e PTERODACTYL_CLIENT_ALLOCATIONS_RANGE_END=25600 -e PANEL_CLIENT_ALLOCATIONS_ENABLED=true \
    -e PANEL_CLIENT_ALLOCATIONS_RANGE_START=25600 -e PANEL_CLIENT_ALLOCATIONS_RANGE_END=25600 \
    -e "HOOK_TOKEN=$HOOK_TOKEN" -v "$here/hook.php:/hook.php:ro" \
    -e MAIL_MAILER=log -e PTERODACTYL_TELEMETRY_ENABLED=false -e RECAPTCHA_ENABLED=false \
    "$@" >/dev/null
}

node() { # name image-ip
  mkdir -p "$run/node-$1"
  cp "$dl/wings-$1" "$run/node-$1/wings"
  cp "$here/node.sh" "$run/node-$1/node.sh"
  docker run -d --name "compat-node-$1" --hostname "node1.$1.example.com" --privileged --userns=host \
    --network "$net" --ip "$2" --network-alias "node1.$1.example.com" \
    --memory 1536m --cpus 0.35 --pids-limit 1500 -e DOCKER_TLS_CERTDIR= \
    -v "compat-node-$1:/var/lib/docker" -v "$run/node-$1:/node" \
    --entrypoint sh "$DIND_IMAGE" /node/node.sh >/dev/null
}

up() {
  secrets
  # shellcheck source=/dev/null
  . "$run/secrets.env"
  # 192.0.2.0/24 is the documentation range: addresses of the stack in a
  # recorded answer are already invented ones.
  docker network create --subnet 192.0.2.0/24 --gateway 192.0.2.1 "$net" >/dev/null
  docker run -d --name compat-db --network "$net" --ip 192.0.2.5 --network-alias db.example.com \
    --memory 640m --cpus 1.5 -e "MARIADB_ROOT_PASSWORD=$DB_ROOT" -v compat-db:/var/lib/mysql \
    "$MARIADB_IMAGE" --innodb-buffer-pool-size=192M >/dev/null
  docker run -d --name compat-redis --network "$net" --ip 192.0.2.6 --network-alias redis.example.com \
    --memory 96m --cpus 0.05 "$REDIS_IMAGE" >/dev/null
  wait_for database docker exec compat-db healthcheck.sh --connect --innodb_initialized
  docker exec -i compat-db sh -c 'exec mariadb -uroot -p"$MARIADB_ROOT_PASSWORD"' <<SQL
CREATE DATABASE pterodactyl; CREATE DATABASE pelican;
CREATE USER 'panel'@'%' IDENTIFIED BY '$DB_PASSWORD';
GRANT ALL ON pterodactyl.* TO 'panel'@'%'; GRANT ALL ON pelican.* TO 'panel'@'%';
CREATE USER 'dbhost'@'%' IDENTIFIED BY '$DB_HOST_PASSWORD';
GRANT ALL ON *.* TO 'dbhost'@'%' WITH GRANT OPTION;
SQL
  # Start-up needs more CPU than the recording; the sum stays below 2.
  docker update --cpus 0.2 compat-db >/dev/null
  # The bundled eggs stay out: the data set uses invented eggs only.
  panel pterodactyl "$PTERODACTYL_PANEL_IMAGE" 192.0.2.2 -e DB_CONNECTION=mysql --entrypoint sh "$PTERODACTYL_PANEL_IMAGE" -c \
    'mkdir -p /app/var; sed -i "s/ --seed//" .github/docker/entrypoint.sh; exec /bin/ash .github/docker/entrypoint.sh supervisord -n -c /etc/supervisord.conf'
  panel pelican "$PELICAN_PANEL_IMAGE" 192.0.2.3 -e DB_CONNECTION=mariadb "$PELICAN_PANEL_IMAGE"
  local name
  for name in pterodactyl pelican; do
    wait_for "$name panel" docker exec compat-redis wget -q -O /dev/null "http://$name.example.com/auth/login"
    echo "$name is up"
  done
  docker update --cpus 0.4 compat-panel-pterodactyl compat-panel-pelican >/dev/null
  node pterodactyl 192.0.2.10
  node pelican 192.0.2.20
  docker exec -d -u nginx compat-panel-pterodactyl php -d memory_limit=256M -S 0.0.0.0:8099 /hook.php
  docker exec -d -u www-data compat-panel-pelican php -d memory_limit=256M -S 0.0.0.0:8099 /hook.php
}

# One recorder per dialect, side by side. The raw recording stays in $run
# and only the redacted copy may leave this machine.
record() { # directory for the redacted fixtures
  local out=${1:?directory for the redacted fixtures} name ip failed=0
  if [ -e "$out" ]; then
    echo "$out exists already" >&2
    return 1
  fi
  mkdir -p "$run/raw" "$out"
  for name in ${COMPAT_DIALECTS:-pterodactyl pelican}; do
    ip=192.0.2.30
    [ "$name" = pterodactyl ] || ip=192.0.2.31
    docker run --rm --name "compat-record-$name" --network "$net" --ip "$ip" \
      --network-alias "target.$name.example.com" --memory 192m --cpus 0.1 \
      --userns=host --cap-drop ALL --security-opt no-new-privileges \
      --env-file "$run/secrets.env" -v "$root/bin:/compat:ro" -v "$run/raw:/raw" -v "$run/node-$name:/node" \
      --entrypoint /compat/compat-record "$DIND_IMAGE" run -dialect "$name" -out /raw -node /node \
      > "$run/record-$name.log" 2>&1 &
  done
  wait
  for name in ${COMPAT_DIALECTS:-pterodactyl pelican}; do
    cat "$run/record-$name.log"
    ! grep -q '^compat-record:' "$run/record-$name.log" || failed=1
  done
  docker run --rm --name compat-redact --network none --memory 192m --cpus 0.5 \
    --userns=host --cap-drop ALL --security-opt no-new-privileges \
    -v "$root/bin:/compat:ro" -v "$run/raw:/raw:ro" -v "$out:/out" \
    --entrypoint /compat/compat-record "$DIND_IMAGE" redact -in /raw -out /out
  return "$failed"
}

down() {
  docker ps -aq --filter name='^compat-' | xargs -r docker rm -f -v
  docker volume ls -q --filter name='^compat-' | xargs -r docker volume rm
  docker network ls -q --filter name="^$net\$" | xargs -r docker network rm
  rm -rf "$run"
  echo "stack removed"
}

purge() {
  down
  docker image rm "$PTERODACTYL_PANEL_IMAGE" "$PELICAN_PANEL_IMAGE" "$MARIADB_IMAGE" "$REDIS_IMAGE" "$DIND_IMAGE" || true
  rm -rf "$root"
}

case ${1:-} in
  fetch | verify | up | record | down | purge) "$@" ;;
  *) sed -n '2,16p' "$0"; exit 2 ;;
esac
