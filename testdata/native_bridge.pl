#!/usr/bin/perl
# Runs the repository's bridge.pl under a native Perl with a native
# Image::ExifTool. Used by TestDifferentialNativeAPI.
use strict;
use warnings;
BEGIN { unshift @INC, $ENV{EXIFTOOL_NATIVE_LIB}; }
my $bridge = $ENV{BRIDGE_PL} or die "BRIDGE_PL not set";
do $bridge or die($@ || $!);
open(my $fh, '<', $ARGV[0]) or die "cannot read request: $!";
local $/;
my $json = <$fh>;
close $fh;
ExifToolGo::run($json);
