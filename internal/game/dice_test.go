package game

import "testing"

func TestEvaluateDiceSelections(t *testing.T) {
	tests := []struct {
		name       string
		selection  string
		result     string
		wantWin    bool
		wantPayout int64
	}{
		{name: "big wins", selection: "big", result: "4,3,4", wantWin: true, wantPayout: 2},
		{name: "big loses", selection: "big", result: "2,3,4", wantWin: false, wantPayout: 0},
		{name: "small wins", selection: "small", result: "2,3,4", wantWin: true, wantPayout: 2},
		{name: "small loses", selection: "small", result: "4,3,4", wantWin: false, wantPayout: 0},
		{name: "odd wins", selection: "odd", result: "1,2,4", wantWin: true, wantPayout: 2},
		{name: "odd loses", selection: "odd", result: "1,2,3", wantWin: false, wantPayout: 0},
		{name: "even wins", selection: "even", result: "1,2,3", wantWin: true, wantPayout: 2},
		{name: "even loses on odd sum", selection: "even", result: "1,2,4", wantWin: false, wantPayout: 0},
		{name: "triple kills big", selection: "big", result: "6,6,6", wantWin: false, wantPayout: 0},
		{name: "triple kills small", selection: "small", result: "1,1,1", wantWin: false, wantPayout: 0},
		{name: "triple kills odd", selection: "odd", result: "2,2,2", wantWin: false, wantPayout: 0},
		{name: "triple kills even", selection: "even", result: "5,5,5", wantWin: false, wantPayout: 0},
		{name: "chinese big", selection: "大", result: "4,3,4", wantWin: true, wantPayout: 2},
		{name: "chinese small", selection: "小", result: "2,3,4", wantWin: true, wantPayout: 2},
		{name: "chinese odd", selection: "单", result: "1,2,4", wantWin: true, wantPayout: 2},
		{name: "chinese even", selection: "双", result: "1,2,5", wantWin: true, wantPayout: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			win, payout := Evaluate(tt.selection, tt.result)
			if win != tt.wantWin || payout != tt.wantPayout {
				t.Fatalf("Evaluate(%q, %q) = %v, %d; want %v, %d", tt.selection, tt.result, win, payout, tt.wantWin, tt.wantPayout)
			}
		})
	}
}

func TestEvaluateDiceRejectsMalformedInput(t *testing.T) {
	tests := []struct {
		selection string
		result    string
	}{
		{selection: "big", result: "1,2"},
		{selection: "big", result: "1,2,3,4"},
		{selection: "big", result: "0,2,3"},
		{selection: "big", result: "7,2,3"},
		{selection: "big", result: "1,x,3"},
		{selection: "unknown", result: "1,2,3"},
	}
	for _, tt := range tests {
		t.Run(tt.selection+"/"+tt.result, func(t *testing.T) {
			if win, payout := Evaluate(tt.selection, tt.result); win || payout != 0 {
				t.Fatalf("Evaluate(%q, %q) = %v, %d; want false, 0", tt.selection, tt.result, win, payout)
			}
		})
	}
}
