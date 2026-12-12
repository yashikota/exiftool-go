# A minimal pure-Perl POSIX, for the two functions ExifTool calls:
# strftime (date formatting) and tzset. The POSIX XS module does not
# build for WASI, so without this the DateFormat option and the CLI's
# -d option silently do nothing.
#
# Limitations against the native module: the guest has no time zone
# database, so tzset is a no-op, times are handled as UTC, and %Z prints
# UTC. ExifTool resolves %z and %s itself before calling strftime.
# Out-of-range fields are normalized arithmetically, like mktime.
package POSIX;

use strict;
use warnings;

our $VERSION = '2.23';

sub tzset { 1 }

sub _floor_div {
    my ($a, $b) = @_;
    my $q = int($a / $b);
    $q-- if ($a % $b) && (($a < 0) != ($b < 0));
    return $q;
}

# Days from 1970-01-01 to y-m-d (Howard Hinnant's civil calendar
# algorithm), for any year including those before the epoch.
sub _days_from_civil {
    my ($y, $m, $d) = @_;
    $y -= 1 if $m <= 2;
    my $era = _floor_div($y, 400);
    my $yoe = $y - $era * 400;
    my $doy = int((153 * ($m > 2 ? $m - 3 : $m + 9) + 2) / 5) + $d - 1;
    my $doe = $yoe * 365 + int($yoe / 4) - int($yoe / 100) + $doy;
    return $era * 146097 + $doe - 719468;
}

sub strftime {
    my ($fmt, $sec, $min, $hour, $mday, $mon, $year) = @_;
    $sec  //= 0;
    $min  //= 0;
    $hour //= 0;
    $mday //= 1;
    $mon  //= 0;
    $year //= 70;

    # Normalize the month first (0-11, possibly out of range), then let
    # the day arithmetic carry overflows like mktime does.
    my $total = ($year + 1900) * 12 + $mon;
    my $y = _floor_div($total, 12);
    my $m = $total - $y * 12 + 1;
    my $days = _days_from_civil($y, $m, 1) + ($mday - 1);
    my $epoch = $days * 86400 + $hour * 3600 + $min * 60 + $sec;

    require Time::Piece;
    my $t = eval { Time::Piece->gmtime($epoch) };
    return $fmt unless $t;
    return $t->strftime($fmt);
}

1;
