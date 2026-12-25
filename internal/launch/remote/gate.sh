# Runs the gate while watching stdin; closing stdin stops the gate and its
# descendants. Values arrive as positional arguments quoted by the launcher.
dir=$1
shift
exec 3<&0

cd "$dir" || {
  printf 'cannot enter worktree %s on host\n' "$dir" >&2
  exit 1
}

# If stdin is already closed, the interrupt arrived before the gate started.
( IFS= read -r _ <&3 ) &
probe=$!
( sleep 0.05; kill -KILL "$probe" 2>/dev/null ) &
probe_killer=$!
wait "$probe"
probe_rc=$?
kill "$probe_killer" 2>/dev/null
wait "$probe_killer" 2>/dev/null
if [ "$probe_rc" -eq 1 ]; then
  exit 0
fi

tree() {
  for c in $(ps -A -o pid= -o ppid= 2>/dev/null | awk -v p="$1" '$2 == p { print $1 }'); do
    tree "$c"
  done
  echo "$1"
}

stop() {
  kill -STOP "$gate" 2>/dev/null
  pids=$(tree "$gate")
  desc=
  for p in $pids; do
    [ "$p" = "$gate" ] || desc="$desc $p"
  done
  kill -STOP $pids 2>/dev/null
  kill -TERM $pids 2>/dev/null
  if [ -n "$desc" ]; then
    kill -CONT $desc 2>/dev/null
  fi
  sleep 0.2
  # Remember descendants before their parent dies and orphans them.
  for p in $(tree "$gate"); do
    [ "$p" = "$gate" ] || desc="$desc $p"
  done
  if [ -n "$desc" ]; then
    kill -KILL $desc 2>/dev/null
  fi
  kill -CONT "$gate" 2>/dev/null
  sleep 0.2
  for p in $(tree "$gate"); do
    [ "$p" = "$gate" ] || kill -KILL "$p" 2>/dev/null
  done
  kill -KILL "$gate" 2>/dev/null
}

"$@" </dev/null 3<&- 2>&1 &
gate=$!

watch() {
  while IFS= read -r _ <&3; do :; done
  stop
}
watch &
watch_pid=$!

wait "$gate"
rc=$?
kill $(tree "$watch_pid") 2>/dev/null
wait "$watch_pid" 2>/dev/null
printf '__RECADO_GATE_EXIT__ %s\n' "$rc" >&2
exit 0
