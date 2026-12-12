package exiftool

import (
	"errors"
	"fmt"
	"strings"
)

// ErrUnsupportedOption is returned for APIOptions that are not allowed.
var ErrUnsupportedOption = errors.New("exiftool: unsupported API option")

// apiOptions lists the ExifTool API options that may be set through
// ReadOptions.APIOptions and WriteOptions.APIOptions.
//
// Options are opt-in because sessions are reused. Not allowed are:
//   - Filter and FilterW, whose values are evaluated as Perl code
//   - options that write to the bridge's output (Verbose, HtmlDump,
//     HtmlDumpBase, TextOut, PrintCSV, Debug, Plot)
//   - options the bridge controls or relies on (Binary, Charset,
//     Duplicates, Exclude, ListJoin, ListItem, PrintConv, Sort, Sort2,
//     Struct and the deprecated List, ListSep, XMPShorthand)
//   - options that change how the sandboxed file names are opened
//     (CharsetFileName, LargeFileSupport, WindowsLongPath, WindowsWideFile)
//   - options whose effect the bridge cannot represent (SavePath and
//     SaveFormat add group families beyond the two Document exposes,
//     StructFormat changes structures from hash references to text)
var apiOptions = []string{
	"ByteOrder", "ByteUnit",
	"CharsetEXIF", "CharsetID3", "CharsetIPTC", "CharsetPhotoshop", "CharsetQuickTime", "CharsetRIFF",
	"Compact", "Composite", "Compress", "CoordFormat", "DateFormat", "Escape",
	"ExtendedXMP", "ExtractEmbedded", "FastScan", "FixBase",
	"Geolocation", "GeolocAltNames", "GeolocFeature", "GeolocMinPop", "GeolocMaxDist",
	"GlobalTimeShift", "GPSQuadrant", "HexTagIDs",
	"IgnoreGroups", "IgnoreMinorErrors", "IgnoreTags", "ImageHashType",
	"KeepUTCTime", "Lang", "LimitLongValues", "ListSplit", "MakerNotes",
	"MissingTagValue", "NoMandatory", "NoMultiExif", "NoPDFList", "NoWarning",
	"Password", "QuickTimeHandler", "QuickTimePad", "QuickTimeUTC",
	"RequestAll", "RequestTags", "SaveBin", "ScanForXMP",
	"StrictDate", "SystemTags", "SystemTimeRes", "TimeZone",
	"Unknown", "UserParam", "Validate", "WriteMode", "XMPAutoConv",
}

var apiOptionNames = func() map[string]string {
	m := make(map[string]string, len(apiOptions))
	for _, name := range apiOptions {
		m[strings.ToLower(name)] = name
	}
	return m
}()

// checkAPIOptions validates opts and returns them with canonical names.
// Names are case-insensitive, as in ExifTool.
func checkAPIOptions(opts map[string]any) (map[string]any, error) {
	if len(opts) == 0 {
		return map[string]any{}, nil
	}
	out := make(map[string]any, len(opts))
	for name, v := range opts {
		canonical, ok := apiOptionNames[strings.ToLower(name)]
		if !ok {
			return nil, fmt.Errorf("%w %q", ErrUnsupportedOption, name)
		}
		if _, dup := out[canonical]; dup {
			return nil, fmt.Errorf("exiftool: API option %q given twice", canonical)
		}
		ev, err := encodeValue(v)
		if err != nil {
			return nil, fmt.Errorf("exiftool: API option %s: %w", canonical, err)
		}
		out[canonical] = ev
	}
	return out, nil
}
