#!/usr/bin/env sh
# Checks that bash, Git and Combine's own Git hooks run in the container image:
# starts the server in it and pushes to a repository made through the API.
set -eu

IMAGE="${1:?usage: $0 <image>}"

docker run --rm --entrypoint sh "$IMAGE" -eu -c '
  /usr/bin/env bash --version | head -n 1
  git --version
  git lfs version
  combine --version

  dir=$(mktemp -d)
  export COMBINE_DATA_PATH="$dir/data"
  export COMBINE_BOOTSTRAP_ADMINS=smoke
  umask 077
  combine admin token create --username smoke --name smoke | sed -n "s/.*token=//p" > "$dir/token"
  test -s "$dir/token"

  combine serve > "$dir/server.log" 2>&1 &
  server=$!
  trap "kill $server 2>/dev/null || true" EXIT

  # Creating the repository also waits for the server.
  tries=0
  until combine repos create smoke --token-file "$dir/token" > "$dir/create.log" 2>&1; do
    tries=$((tries + 1))
    if [ "$tries" -ge 30 ] || ! kill -0 "$server" 2>/dev/null; then
      cat "$dir/create.log" "$dir/server.log"
      exit 1
    fi
    sleep 1
  done

  git init -b main "$dir/work" >/dev/null
  cd "$dir/work"
  git config user.name Smoke
  git config user.email smoke@example.com
  echo "hello" > README.md
  git add README.md
  git commit -m "smoke test" >/dev/null

  repo="$COMBINE_DATA_PATH/repos/smoke.git"
  # This hook runs beside the one of Combine and shows that bash ran them.
  printf "#!/usr/bin/env bash\ntouch \"%s/bash-ran\"\n" "$dir" > "$repo/hooks/pre-receive.d/smoke"
  chmod +x "$repo/hooks/pre-receive.d/smoke"
  if ! git -c "http.extraHeader=Authorization: Bearer $(cat "$dir/token")" push http://localhost:23232/smoke.git main; then
    cat "$dir/server.log"
    exit 1
  fi
  test -f "$dir/bash-ran"
  git --git-dir="$repo" show-ref --verify refs/heads/main

  # The hook of Combine really runs: it refuses a repository that it does not know.
  if COMBINE_BIN_PATH=$(command -v combine) COMBINE_REPO_NAME=unknown COMBINE_USERNAME=smoke COMBINE_AUTH_SUBJECT=smoke \
    git push "$repo" main:refs/heads/refused > "$dir/refused.log" 2>&1; then
    echo "the pre-receive hook of Combine did not run"
    exit 1
  fi
  if ! grep "merge policy: cannot push refs/heads/refused to unknown" "$dir/refused.log"; then
    cat "$dir/refused.log"
    exit 1
  fi
  echo "container smoke test passed"
'
