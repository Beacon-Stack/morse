package release

import (
	"reflect"
	"testing"
)

func TestParse(t *testing.T) {
	cases := map[string]Info{
		"Breaking.Bad.S01E01.1080p.BluRay.x264-CtrlHD.mkv": {
			Resolution: "1080p", Source: "bluray", VideoCodec: "h264", Group: "ctrlhd"},
		"/data/tv/Show/Season 01/Show - S01E02 - Title [WEBDL-1080p][EAC3 5.1][h265]-NTb.mkv": {
			Resolution: "1080p", Source: "web", VideoCodec: "h265", AudioCodec: "eac3", Group: "ntb"},
		"The.Movie.2019.2160p.WEB-DL.DDP5.1.HEVC-GROUP": {
			Resolution: "2160p", Source: "web", VideoCodec: "h265", AudioCodec: "eac3", Group: "group"},
		"Show.S02E03.720p.HDTV.x264-DIMENSION[rarbg].mp4": {
			Resolution: "720p", Source: "hdtv", VideoCodec: "h264", Group: "dimension"},
		"Old.Film.1999.DVDRip.XviD.AC3-ORPHEUS.avi": {
			Source: "dvd", VideoCodec: "xvid", AudioCodec: "ac3", Group: "orpheus"},
		"Movie (2020) Blu-Ray 1080p DTS x264": {
			Resolution: "1080p", Source: "bluray", VideoCodec: "h264", AudioCodec: "dts"},
		// A trailing codec or tag is not a release group.
		"Show.S01E01.1080p.WEB.h264-REPACK": {Resolution: "1080p", Source: "web", VideoCodec: "h264"},
		"Some-Movie-x264":                   {VideoCodec: "h264"},
		"Just A Title.mkv":                  {},
		"":                                  {},
	}
	for in, want := range cases {
		if got := Parse(in); got != want {
			t.Errorf("Parse(%q)\n  got  %+v\n  want %+v", in, got, want)
		}
	}
}

func TestParse_ZeroValue(t *testing.T) {
	if !Parse("Just A Title").IsZero() {
		t.Error("a plain title should yield no release info")
	}
	if Parse("X.1080p").IsZero() {
		t.Error("a resolution should be recognised")
	}
}

func TestIsVideoFile(t *testing.T) {
	for _, p := range []string{"a.mkv", "/x/y/B.MP4", "c.m2ts", "d.avi"} {
		if !IsVideoFile(p) {
			t.Errorf("IsVideoFile(%q) = false", p)
		}
	}
	for _, p := range []string{"a.srt", "b.txt", "c", "d.mkv.part", "/etc/passwd"} {
		if IsVideoFile(p) {
			t.Errorf("IsVideoFile(%q) = true", p)
		}
	}
}

// Subtitle sites describe releases loosely; the group can be anywhere.
func TestGroups(t *testing.T) {
	cases := map[string][]string{
		"DVDRip ORPHEUS":   {"orpheus"},
		"Bluray-CtrlHD":    {"ctrlhd"},
		"BluRayREWARD":     {"blurayreward"}, // run together: one token, no group found
		"LOL, DIMENSION":   {"lol", "dimension"},
		"720p.WEB.x264":    nil,
		"0tv":              {"0tv"},
		"TSV.BDRip":        {"tsv"},
		"PROPER.REPACK.aa": {"aa"},
	}
	for in, want := range cases {
		if got := Groups(in); !reflect.DeepEqual(got, want) {
			t.Errorf("Groups(%q) = %v; want %v", in, got, want)
		}
	}
}
