#!/usr/bin/env sh
set -eu

IMAGE="${1:?usage: $0 <image>}"

docker run --rm --entrypoint sh "$IMAGE" -eu -c '
  /usr/bin/env bash --version | head -n 1
  git --version
  git lfs version
  combine --version

  export COMBINE_DATA_PATH=/tmp/smoke-data
  export COMBINE_BIN_PATH=/usr/local/bin/combine
  export COMBINE_REPO_NAME=smoke

  repo="$COMBINE_DATA_PATH/repos/smoke.git"
  mkdir -p "$repo/hooks/pre-receive.d"
  git init --bare "$repo" >/dev/null

  cat > "$repo/hooks/pre-receive" <<'\''HOOK'\''
#!/usr/bin/env bash
data=$(cat)
exitcodes=""
hookname=$(basename "$0")
GIT_DIR=${GIT_DIR:-$(dirname "$0")/..}
for hook in ${GIT_DIR}/hooks/${hookname}.d/*; do
  test -x "${hook}" && test -f "${hook}" || continue
  echo "${data}" | "${hook}" "$@"
  exitcodes="${exitcodes} $?"
done
for i in ${exitcodes}; do
  [ ${i} -eq 0 ] || exit ${i}
done
HOOK
  chmod +x "$repo/hooks/pre-receive"

  cat > "$repo/hooks/pre-receive.d/combine" <<'\''COMBINE_HOOK'\''
#!/usr/bin/env bash
if [ -z "$COMBINE_REPO_NAME" ]; then
  exit 1
fi
"${COMBINE_BIN_PATH}" hook pre-receive
COMBINE_HOOK
  chmod +x "$repo/hooks/pre-receive.d/combine"

  git -C /tmp init -b main work >/dev/null
  git -C /tmp/work config user.name Smoke
  git -C /tmp/work config user.email smoke@example.com
  echo "hello" > /tmp/work/README.md
  git -C /tmp/work add README.md
  git -C /tmp/work commit -m "smoke test" >/dev/null
  git -C /tmp/work push "$repo" main
  git --git-dir="$repo" show-ref --verify refs/heads/main
'
