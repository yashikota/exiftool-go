# Upstream metadata round-trip fixtures

`PDF2.pdf` is unmodified from [ExifTool 13.69](https://github.com/exiftool/exiftool/blob/1d9781837a899e285f3ee4a44929e0bfda5d1abf/t/images/PDF2.pdf), under the same terms as ExifTool (Perl Artistic License or GPL).

SHA-256: `77ccc84e027d4392f48f0ccd4db01db1b0cc5f56224b8e7ffdac513e88e0e938`.

The other test images and `PDF.pdf` are already in the [upstream corpus](corpus/README.md).

| Cases adapted from | Checks |
| --- | --- |
| [PDF.t](https://github.com/exiftool/exiftool/blob/1d9781837a899e285f3ee4a44929e0bfda5d1abf/t/PDF.t) | PDF with and without existing Info metadata; write to a copy or in place, edit/delete Info while retaining XMP, verify page count and original PDF prefix, and revert metadata updates byte-for-byte. An incremental PDF edit is not secure redaction. |
| [PNG.t](https://github.com/exiftool/exiftool/blob/1d9781837a899e285f3ee4a44929e0bfda5d1abf/t/PNG.t) and [ExifTool.t](https://github.com/exiftool/exiftool/blob/1d9781837a899e285f3ee4a44929e0bfda5d1abf/t/ExifTool.t) | Write/edit/delete Artist in PNG and JPEG, require identical decoded pixels. |
| Corpus GIF | Write/edit/delete XMP title, require identical decoded frames and animation settings. |
| [RIFF.t](https://github.com/exiftool/exiftool/blob/1d9781837a899e285f3ee4a44929e0bfda5d1abf/t/RIFF.t) | Write/edit/delete WebP EXIF comment, require identical compressed image and alpha chunks. |
