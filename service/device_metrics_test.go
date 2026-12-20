package service

import (
	"errors"
	"math"
	"testing"
)

func TestNewDeviceMetricsValidates(t *testing.T) {
	m, err := newDeviceMetrics(813, 500, 0)
	if err != nil || m.dpr != 1 {
		t.Fatalf("dpr 0 means not given = 1: %+v %v", m, err)
	}
	for _, c := range []struct {
		name string
		w, h uint32
		dpr  float64
	}{
		{"NaN", 813, 500, math.NaN()},
		{"Inf", 813, 500, math.Inf(1)},
		{"negative", 813, 500, -1.5},
		{"narrow", 63, 500, 1},
		{"short", 813, 10, 1},
		{"zero", 0, 0, 1},
		{"view too wide", 8200, 500, 2},
		{"view too tall", 800, 6000, 3},
	} {
		if _, err := newDeviceMetrics(c.w, c.h, c.dpr); !errors.Is(err, errViewportArgument) {
			t.Errorf("%s: want errViewportArgument, got %v", c.name, err)
		}
	}
	if _, err := newDeviceMetrics(8192, 4096, 2); err != nil {
		t.Fatalf("16384 device px is allowed: %v", err)
	}
}

func TestViewSizeIsDevicePixels(t *testing.T) {
	// Rounded down, the way Chromium itself sizes the view (813 × 1.5 = 1219.5 → 1219, measured on Edge 159).
	for _, c := range []struct {
		w, h         uint32
		dpr          float64
		wantW, wantH int
	}{
		{813, 500, 1, 813, 500},
		{813, 500, 1.25, 1016, 625},
		{813, 500, 1.5, 1219, 750},
		{901, 555, 1.5, 1351, 832},
		{812, 501, 2, 1624, 1002},
		{777, 433, 1.75, 1359, 757},
		{1700, 1000, 2, 3400, 2000},
		{1000, 700, 1.1, 1100, 770},
	} {
		m, err := newDeviceMetrics(c.w, c.h, c.dpr)
		if err != nil {
			t.Fatal(err)
		}
		if w, h := m.viewSize(); w != c.wantW || h != c.wantH {
			t.Errorf("%dx%d@%g: view %dx%d, want %dx%d", c.w, c.h, c.dpr, w, h, c.wantW, c.wantH)
		}
	}
}

func TestDeviceMetricsCDPParams(t *testing.T) {
	m, _ := newDeviceMetrics(813, 500, 1.5)
	o := m.overrideParams()
	for k, want := range map[string]any{
		"width": 813, "height": 500, "deviceScaleFactor": 1.5, "scale": 1.5, "dontSetVisibleSize": true,
		"screenWidth": 813, "screenHeight": 500, "mobile": false,
	} {
		if o[k] != want {
			t.Errorf("override %s = %v, want %v", k, o[k], want)
		}
	}
	if v := m.visibleSizeParams(); v["width"] != 1219 || v["height"] != 750 {
		t.Errorf("visible size %v, want 1219x750", v)
	}
	s := captureParams(0, m)
	if s["format"] != "jpeg" || s["quality"] != screencastJPEGQuality || s["everyNthFrame"] != 1 {
		t.Errorf("screencast params %v", s)
	}
	if _, capped := s["maxWidth"]; capped {
		t.Errorf("screencast params %v: no size cap (Chromium floors the view's last pixel under one)", s)
	}
	if _, capped := s["maxHeight"]; capped {
		t.Errorf("screencast params %v: no size cap", s)
	}
}

func TestToViewScalesPositionsOnly(t *testing.T) {
	m, _ := newDeviceMetrics(813, 500, 1.5)
	if x, y := m.toView(320.5, 220); x != 480.75 || y != 330 {
		t.Errorf("toView = %v,%v, want 480.75,330", x, y)
	}
	if x, y := (deviceMetrics{}).toView(10, 20); x != 10 || y != 20 {
		t.Errorf("before any metrics the view is the CSS viewport: %v,%v", x, y)
	}
	ps := &pageSession{metrics: m}
	p := ps.mouseEventParams("mouseWheel", 100, 40, map[string]any{"deltaX": 0.0, "deltaY": 300.0})
	if p["type"] != "mouseWheel" || p["x"] != 150.0 || p["y"] != 60.0 || p["deltaY"] != 300.0 {
		t.Errorf("wheel params %v: position scaled, delta kept", p)
	}
}

func TestFrameMetricsMatchesBySize(t *testing.T) {
	prev, _ := newDeviceMetrics(813, 500, 1)
	cur, _ := newDeviceMetrics(813, 500, 1.5)
	if m, ok := frameMetrics(1220, 750, cur, prev); !ok || m != cur {
		t.Errorf("current-size frame: %+v %v", m, ok)
	}
	if m, ok := frameMetrics(1219, 751, cur, prev); !ok || m != cur {
		t.Errorf("Chromium rounding (±1 px) still matches: %+v %v", m, ok)
	}
	if m, ok := frameMetrics(813, 500, cur, prev); !ok || m != prev {
		t.Errorf("a frame from before the change carries the previous dpr: %+v %v", m, ok)
	}
	if _, ok := frameMetrics(1370, 905, cur, prev); ok {
		t.Error("a frame of unknown geometry must not match")
	}
	if _, ok := frameMetrics(1220, 750, deviceMetrics{}, deviceMetrics{}); ok {
		t.Error("nothing applied yet: nothing matches")
	}
}
