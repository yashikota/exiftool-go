# AVIF regression fixture

`QuickTime.avif` is the unmodified [ExifTool 13.69 fixture](https://github.com/exiftool/exiftool/blob/1d9781837a899e285f3ee4a44929e0bfda5d1abf/t/images/QuickTime.avif). It is distributed under the same terms as ExifTool (the Perl Artistic License or the GPL), like the fixtures in [corpus](corpus/README.md).

SHA-256: `089bd15952000c33b2d722275c3a4f53cbeb2de3257d83697117310c00981026`.

The source deliberately has no EXIF item. Its AVIF alternate group uses ID 4, which is the next number after the image items. The regression first adds EXIF, then writes a new value to the resulting EXIF item. Both cases check metadata read-back and the original primary-image, alternate-group and gain-map references. They do not measure HDR rendering on a particular platform.
