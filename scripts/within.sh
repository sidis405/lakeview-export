# Sourced by the signoff scripts: `within <seconds> <command...>` runs the
# command and stops it once the time is up, exiting 124 as GNU timeout does. A
# hung `gh` call would otherwise leave the poller's log empty for good, and
# macOS ships no `timeout`.
within() {
  perl -e '
    my $seconds = shift;
    my $pid = fork // exit 127;
    exec @ARGV or exit 127 unless $pid;
    $SIG{ALRM} = sub { kill "TERM", $pid; exit 124 };
    alarm $seconds;
    waitpid $pid, 0;
    exit($? & 127 ? 128 + ($? & 127) : $? >> 8);
  ' "$@"
}
