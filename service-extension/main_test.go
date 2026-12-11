package main

import "testing"

func TestValidateMaxRes(t *testing.T) {
	tests := []struct {
		name    string
		rawURL  string
		wantErr bool
	}{
		{
			name:    "valid full URL from x-client-request-url",
			rawURL:  "https://media.example.com/videos/manifest.mpd?maxres=720&country=in&hdnts=FullPath~Expires=1796965185~Data=maxres=720,country=in~hmac=examplehmac123456",
			wantErr: false,
		},
		{
			name:    "tampered full URL from x-client-request-url",
			rawURL:  "https://media.example.com/videos/manifest.mpd?maxres=1080&country=in&hdnts=FullPath~Expires=1796965185~Data=maxres=720,country=in~hmac=examplehmac123456",
			wantErr: true,
		},
		{
			name:    "valid hdnts signed path",
			rawURL:  "/videos/manifest.mpd?maxres=720&country=in&hdnts=FullPath~Expires=1796965185~Data=maxres=720,country=in~hmac=examplehmac123456",
			wantErr: false,
		},
		{
			name:    "tampered hdnts signed path (maxres raised to 1080)",
			rawURL:  "/videos/manifest.mpd?maxres=1080&country=in&hdnts=FullPath~Expires=1796965185~Data=maxres=720,country=in~hmac=examplehmac123456",
			wantErr: true,
		},
		{
			name:    "stripped maxres query param with hdnts token",
			rawURL:  "/videos/manifest.mpd?country=in&hdnts=FullPath~Expires=1796965185~Data=maxres=720,country=in~hmac=examplehmac123456",
			wantErr: true,
		},
		{
			name:    "valid hdnea signed path",
			rawURL:  "/episodes6/283288_hd.mpd?maxres=720&country=in&hdnea=FullPath~Expires=1796117604~Data=maxres=720,country=in~hmac=examplehmac123456",
			wantErr: false,
		},
		{
			name:    "valid URL-encoded hdnts token",
			rawURL:  "/episodes6/283288_hd.mpd?maxres=720&country=in&hdnts=FullPath%7EExpires%3D1796117604%7EData%3Dmaxres%3D720%2Ccountry%3Din%7Ehmac%3Dabc",
			wantErr: false,
		},
		{
			name:    "valid lowercase data key in hdnea",
			rawURL:  "/episodes6/283288_hd.mpd?maxres=480&hdnea=FullPath~Expires=1796117604~data=country=in,maxres=480~hmac=abc",
			wantErr: false,
		},
		{
			name:    "added maxres query param without token Data maxres",
			rawURL:  "/episodes6/283288_hd.mpd?maxres=1080&country=in",
			wantErr: true,
		},
		{
			name:    "duplicate maxres query params (HTTP parameter pollution)",
			rawURL:  "/episodes6/283288_hd.mpd?maxres=720&maxres=1080&hdnts=FullPath~Expires=1796117604~Data=maxres=720,country=in~hmac=abc",
			wantErr: true,
		},
		{
			name:    "neither maxres query nor Data maxres present (e.g. media segment)",
			rawURL:  "/episodes6/seg_001.m4s?hdnts=FullPath~Expires=1796117604~hmac=abc",
			wantErr: false,
		},
		{
			name:    "no query string at all",
			rawURL:  "/episodes6/seg_001.m4s",
			wantErr: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateMaxRes(tc.rawURL)
			if tc.wantErr && err == nil {
				t.Errorf("expected error (403), got nil for %q", tc.rawURL)
			}
			if !tc.wantErr && err != nil {
				t.Errorf("expected nil (allow), got error %v for %q", err, tc.rawURL)
			}
		})
	}
}
