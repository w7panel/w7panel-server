# Executed verbatim on the node Agent. Only the arguments contain volume paths.
use strict;
use warnings;
use Fcntl qw(O_RDONLY O_DIRECTORY O_NOFOLLOW F_SETFD);

sub directory {
    sysopen(my $dir, $_[0], O_RDONLY | O_DIRECTORY | O_NOFOLLOW) or die "open directory";
    return $dir;
}

sub mount_id {
    open(my $info, '<', '/proc/self/fdinfo/' . fileno($_[0])) or die "open fdinfo";
    while (<$info>) {
        return $1 if /^mnt_id:\s+(\d+)/;
    }
    die "missing mount id";
}

my $base = shift;
my $root = directory($base);
my $mount = mount_id($root);
if (index($base, '/proc/1/root/') == 0) {
    die "volume not mounted" if mount_id(directory("$base/..")) == $mount;
}

my @dirs;
for my $path (@ARGV) {
    die "empty path" unless length $path;
    my $dir = $root;
    for my $part (split m{/}, $path, -1) {
        die "invalid path" if $part eq '' || $part eq '.' || $part eq '..';
        $dir = directory('/proc/self/fd/' . fileno($dir) . '/' . $part);
        die "nested mount" if mount_id($dir) != $mount;
    }
    fcntl($dir, F_SETFD, 0) or die "retain directory";
    push @dirs, $dir;
}
die "missing path" unless @dirs;
$ENV{LC_ALL} = 'C';
exec '/usr/bin/du', '-sxc', '-B1', '--', map { '/proc/self/fd/' . fileno($_) . '/.' } @dirs;
die "start du";
