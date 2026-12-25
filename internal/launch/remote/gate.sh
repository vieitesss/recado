# Runs the gate while watching stdin; closing stdin stops the gate and its
# descendants. Values arrive as positional arguments quoted by the launcher.
dir=$1
shift
exec 3<&0

cd "$dir" || {
  printf 'cannot enter worktree %s on host\n' "$dir" >&2
  exit 1
}

tree() {
  for c in $(ps -A -o pid= -o ppid= 2>/dev/null | awk -v p="$1" '$2 == p { print $1 }'); do
    tree "$c"
  done
  echo "$1"
}

"$@" </dev/null 3<&- 2>&1 &
gate=$!
{
  cat <&3 >/dev/null
  trap '' TERM # outlive the launcher's watcher kill while cleaning up
  pids=$(tree "$gate")
  kill -TERM $pids 2>/dev/null
  sleep 0.2
  kill -KILL $pids $(tree "$gate") 2>/dev/null
} 2>/dev/null >&2 &
watch=$!

wait "$gate"
rc=$?
kill $(tree "$watch") 2>/dev/null
wait "$watch" 2>/dev/null
printf '__RECADO_GATE_EXIT__ %s\n' "$rc" >&2
exit 0
