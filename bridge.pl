# Bridge between the Go API and Image::ExifTool. Loaded once per session.
#
# Each request is a JSON object passed as UTF-8 bytes to ExifToolGo::run,
# which prints exactly one JSON response on STDOUT.
#
# Value encoding (both directions):
#   string / number  -> JSON string / number
#   list             -> JSON array
#   structure        -> JSON object
#   binary           -> {"$binary": {"size": N, "hex": "..."}}   (response)
#                       {"$binary": "<hex>"}                     (request)
package ExifToolGo;

use strict;
use warnings;
use Image::ExifTool;
use JSON::PP;

my $decoder = JSON::PP->new->utf8;
# ExifTool works with UTF-8 byte strings, so the response is encoded without
# the utf8 flag to avoid double encoding.
my $encoder = JSON::PP->new->canonical;
our $with_data = 1; # include binary data in read responses

# API options a request may set, sent by Go when the session starts.
my %allowed_options;
sub allow_options { %allowed_options = map { $_ => 1 } @_ }

sub run {
    my ($json) = @_;
    # The session is reused, so nothing a request does may outlive it. The
    # TimeZone option sets the process-wide $ENV{TZ}.
    my $tz = $ENV{TZ};
    my $res = eval {
        my $req = to_bytes($decoder->decode($json));
        my $op = $req->{op} // '';
        $op eq 'read'    ? do_read($req)
      : $op eq 'write'   ? do_write($req)
      : $op eq 'version' ? { version => "$Image::ExifTool::VERSION" }
      : die "unknown operation '$op'\n";
    };
    unless ($res) {
        my $err = $@ || 'unknown error';
        $err =~ s/\s+\z//;
        $res = { fatal => $err };
    }
    if (($ENV{TZ} // '') ne ($tz // '')) {
        if (defined $tz) { $ENV{TZ} = $tz } else { delete $ENV{TZ} }
        eval { require POSIX; POSIX::tzset() };
    }
    print $encoder->encode($res);
}

# Decoded JSON holds character strings; ExifTool expects UTF-8 bytes.
sub to_bytes {
    my ($v) = @_;
    my $r = ref $v;
    return [ map { to_bytes($_) } @$v ] if $r eq 'ARRAY';
    if ($r eq 'HASH') {
        if (keys %$v == 1 and exists $v->{'$binary'}) {
            my $data = pack('H*', $v->{'$binary'});
            return \$data;
        }
        my %h;
        for my $k (keys %$v) {
            my $kb = $k;
            utf8::encode($kb) if utf8::is_utf8($kb);
            $h{$kb} = to_bytes($v->{$k});
        }
        return \%h;
    }
    return($v ? 1 : 0) if $r eq 'JSON::PP::Boolean';
    utf8::encode($v) if defined $v and not $r and utf8::is_utf8($v);
    return $v;
}

sub out_value {
    my ($v) = @_;
    my $r = ref $v;
    return $v unless $r;
    return [ map { out_value($_) } @$v ] if $r eq 'ARRAY';
    if ($r eq 'HASH') {
        my %h;
        for my $k (keys %$v) {
            next if $k eq '_ordered_keys_';
            $h{$k} = out_value($v->{$k});
        }
        return \%h;
    }
    if ($r eq 'SCALAR') {
        my $data = $$v;
        $data = '' unless defined $data;
        # Without the Binary option ExifTool returns a placeholder instead of
        # the data itself.
        if ($data =~ /^\(?Binary data (\d+) bytes/) {
            return { '$binary' => { size => $1 + 0 } };
        }
        # Requested tags come with their data even without the Binary option.
        return { '$binary' => { size => length($data) } } unless $with_data;
        return { '$binary' => { size => length($data), hex => unpack('H*', $data) } };
    }
    return "$v";
}

sub is_diagnostic {
    my ($et, $key) = @_;
    my $name = Image::ExifTool::GetTagName($key);
    return '' unless $name eq 'Error' or $name eq 'Warning';
    return '' unless ($et->GetGroup($key, 0) // '') eq 'ExifTool';
    return $name;
}

# Error and Warning are collected from every tag found, independently of the
# tags the caller selected, so that selecting tags can never hide a failure.
sub diagnostics {
    my ($et) = @_;
    my (@errors, @warnings);
    my $diag = $et->GetInfo('Error', 'Warning');
    for my $key ($et->GetTagList($diag, 'File')) {
        my $kind = is_diagnostic($et, $key) or next;
        my $msg = $diag->{$key};
        next unless defined $msg;
        push @{ $kind eq 'Error' ? \@errors : \@warnings }, ref $msg ? join(', ', @$msg) : "$msg";
    }
    return (\@errors, \@warnings);
}

sub common_options {
    my ($et, $req) = @_;
    my $opts = $req->{options} || {};
    # Go validates the options too; this is the last line of defense
    # against options such as Filter, whose values are evaluated as code.
    for my $name (keys %$opts) {
        die "unsupported API option '$name'\n" unless $allowed_options{$name};
    }
    $et->Options(%$opts) if %$opts;
}

sub do_read {
    my ($req) = @_;
    my $et = Image::ExifTool->new;
    $et->Options(
        Duplicates => 1,
        ListJoin   => undef,
        PrintConv  => $req->{raw} ? 0 : 1,
        Binary     => $req->{binary} ? 1 : 0,
        Struct     => $req->{struct} ? 1 : 0,
    );
    common_options($et, $req);

    my @tags = @{ $req->{tags} || [] };
    @tags = ('*') unless @tags;
    my @exclude = map { my $t = $_; $t =~ s/^-+//; "-$t" } @{ $req->{exclude} || [] };
    # Tags that are not requested are not even stored, so the diagnostics
    # are requested explicitly. Exclusions are applied afterwards so that
    # they cannot hide diagnostics either.
    $et->ImageInfo($req->{path}, [ @tags, 'Error', 'Warning' ]);
    my $info = $et->GetInfo([ @tags, @exclude ]);
    local $ExifToolGo::with_data = $req->{binary} ? 1 : 0;

    my @out;
    for my $key ($et->GetTagList($info, 'File')) {
        next if is_diagnostic($et, $key);
        my $value = $info->{$key};
        # A list with a single item comes back as a plain value.
        my $ti = $$et{TAG_INFO}{$key};
        $value = [ $value ] if $ti and $ti->{List} and not ref $value;
        push @out, {
            key    => $key,
            name   => Image::ExifTool::GetTagName($key),
            group0 => scalar($et->GetGroup($key, 0)),
            group1 => scalar($et->GetGroup($key, 1)),
            value  => out_value($value),
        };
    }
    my ($errors, $warnings) = diagnostics($et);
    return { tags => \@out, errors => $errors, warnings => $warnings };
}

sub do_write {
    my ($req) = @_;
    my $et = Image::ExifTool->new;
    common_options($et, $req);

    my (@errors, @warnings);
    for my $edit (@{ $req->{edits} || [] }) {
        my $op = $edit->{op};
        my %o;
        $o{Type}     = 'ValueConv' if $req->{raw};
        $o{AddValue} = 1 if $op eq 'add';
        $o{DelValue} = 1 if $op eq 'remove';
        my $value = $op eq 'delete' ? undef : $edit->{value};
        my ($n, $err) = $et->SetNewValue($edit->{tag}, $value, %o);
        if ($n) {
            push @warnings, $err if $err;
        } else {
            push @errors, $err || "Can't write $edit->{tag}";
        }
    }
    return { result => 0, errors => \@errors, warnings => \@warnings } if @errors;

    my $result = $et->WriteInfo($req->{src}, $req->{dst});
    my ($errs, $warns) = diagnostics($et);
    push @warnings, @$warns;
    return { result => $result + 0, errors => $errs, warnings => \@warnings };
}

1;
