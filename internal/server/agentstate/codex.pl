# Records what Codex is doing for Anvil: codex.pl FILE, with Codex's terminal
# output as input. Codex announces its state in OSC 7501 sequences, which tmux
# does not pass on.
use strict;
use warnings;

my $file = shift;
my %states = (idle => 'idle', done => 'idle', working => 'working', error => 'waiting error');
my ($buffer, $last) = ('', '');
while (sysread(STDIN, my $chunk, 65536)) {
    $buffer .= $chunk;
    while ($buffer =~ s/^.*?\e\]7501;([^\a\e]*)(?:\a|\e\\)//s) {
        my %field = map { my ($key, $value) = split /=/, $_, 2; ($key => $value // '') } split /[:;]/, $1;
        my $name = $field{state} // '';
        my $state = $name eq 'blocked' ? 'waiting ' . (($field{kind} // '') eq 'permission' ? 'permission' : 'question') : $states{$name};
        next if !defined $state || $state eq $last;
        $last = $state;
        open(my $out, '>', "$file.$$") or next;
        print $out "$state\n";
        close($out) and rename("$file.$$", $file);
    }
    # Keep only what could be the start of the next sequence.
    $buffer = substr($buffer, -256) if length($buffer) > 256;
}
