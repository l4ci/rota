# Wait for the fake events server to bind, stopping early if it failed to start.
# Callers own the process and its cleanup, and supply their assertion message.
wait_herdr_socket() {
  local sock="$1" pid="$2" i
  for ((i = 0; i < 50; i++)); do
    [ ! -S "$sock" ] || return 0
    kill -0 "$pid" 2>/dev/null || return 1
    sleep 0.1
  done
  [ -S "$sock" ]
}
