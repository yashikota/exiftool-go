# A minimal pure-Perl POSIX, for the two functions ExifTool calls:
# strftime (date formatting) and tzset. The POSIX XS module does not
# build for WASI, so without this the DateFormat option and the CLI's
# -d option silently do nothing.
package POSIX;

use strict;
use warnings;

our $VERSION = '2.23';

sub tzset { 1 }

sub strftime {
    my ($fmt, $sec, $min, $hour, $mday, $mon, $year) = @_;
    $sec  //= 0;
    $min  //= 0;
    $hour //= 0;
    $mday //= 1;
    $mon  //= 0;
    $year //= 70;
    require Time::Local;
    require Time::Piece;
    my $epoch = Time::Local::timegm($sec, $min, $hour, $mday, $mon, $year + 1900);
    return Time::Piece->gmtime($epoch)->strftime($fmt);
}

1;
