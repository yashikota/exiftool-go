# MOV and HEIC regression fixtures

The metadata-only tests use `corpus/QuickTime.mov` and `corpus/QuickTime.heic`, which match ExifTool 13.69 [QuickTime.t](https://github.com/exiftool/exiftool/blob/1d9781837a899e285f3ee4a44929e0bfda5d1abf/t/QuickTime.t) fixtures. The upstream MOV has an empty media-data box; do not use it to test preservation of audio or video samples.

`generated-av.mov` is a synthetic 1-second audio/video fixture. FFmpeg 7.1.6 generated it from test bars and a sine wave:

```sh
ffmpeg -f lavfi -i 'testsrc=size=24x16:rate=4:duration=1' \
  -f lavfi -i 'sine=frequency=440:sample_rate=8000:duration=1' \
  -map 0:v:0 -map 1:a:0 -c:v png -pix_fmt rgb24 -threads:v 1 \
  -c:a pcm_u8 -fflags +bitexact -flags:v +bitexact -flags:a +bitexact \
  -movflags +faststart -map_metadata -1 generated-av.mov
```

SHA-256: `d1bf0b744c6ad6f41c5a79410fe7b1243dd4dd17d3b0359ca0474b2519255716`. Independently, ffprobe reports 4 nonempty video and 8 nonempty audio packets and FFmpeg decodes both tracks. The Go test needs neither tool: it verifies the original compressed/uncompressed sample bytes, both tracks' sample and time tables, and each chunk's offset relative to the media payload after adding a QuickTime title. This is not a general MOV validator.
