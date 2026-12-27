package calib

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"digital-twin-platform/api/internal/model"
)

// TestCalibrationCasesRegression loads the shared calibration cases file (also
// used by scripts/calibration_validate.py) and asserts that the Go DLT solver
// meets the per-case thresholds, including the negative control.
type calibCase struct {
	ID          string             `json:"id"`
	CameraID    string             `json:"camera_id"`
	CameraCode  string             `json:"camera_code"`
	Description string             `json:"description"`
	Points      []model.SolvePoint `json:"points"`
	Matrix      [][]float64        `json:"matrix"`
	Thresholds  map[string]float64 `json:"thresholds"`
	ExpectFail  bool               `json:"expect_fail"`
}

type calibCasesFile struct {
	Defaults struct {
		Thresholds map[string]float64 `json:"thresholds"`
	} `json:"defaults"`
	Cases []calibCase `json:"cases"`
}

func percentile(values []float64, fraction float64) float64 {
	if len(values) == 0 {
		return 0
	}
	ordered := append([]float64(nil), values...)
	sort.Float64s(ordered)
	index := int(math.Ceil(fraction*float64(len(ordered)))) - 1
	if index < 0 {
		index = 0
	}
	if index >= len(ordered) {
		index = len(ordered) - 1
	}
	return ordered[index]
}

func caseThresholds(defaults, overrides map[string]float64) map[string]float64 {
	out := map[string]float64{"rmse_m": 1.0, "max_m": 2.5, "p95_m": 2.0}
	for key, value := range defaults {
		out[key] = value
	}
	for key, value := range overrides {
		out[key] = value
	}
	return out
}

func TestCalibrationCasesRegression(t *testing.T) {
	path := filepath.Join("..", "..", "..", "..", "docs", "examples", "calibration_cases.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read calibration cases %s: %v", path, err)
	}
	var doc calibCasesFile
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse calibration cases: %v", err)
	}
	if len(doc.Cases) < 4 {
		t.Fatalf("expected at least 4 calibration cases, got %d", len(doc.Cases))
	}
	sawNegativeControl := false
	for _, tc := range doc.Cases {
		t.Run(tc.ID, func(t *testing.T) {
			thresholds := caseThresholds(doc.Defaults.Thresholds, tc.Thresholds)
			var matrix [3][3]float64
			source := "solved-dlt"
			if len(tc.Matrix) == 3 {
				source = "stored-matrix"
				for r := 0; r < 3; r++ {
					if len(tc.Matrix[r]) != 3 {
						t.Fatalf("stored matrix row %d has %d values", r, len(tc.Matrix[r]))
					}
					for c := 0; c < 3; c++ {
						matrix[r][c] = tc.Matrix[r][c]
					}
				}
			} else {
				result, solveErr := Solve(tc.Points)
				if solveErr != nil {
					t.Fatalf("solve: %v", solveErr)
				}
				matrix = result.Matrix
			}
			residuals := make([]float64, 0, len(tc.Points))
			for _, point := range tc.Points {
				wx, wy, ok := Project(matrix, point.PX, point.PY)
				if !ok {
					t.Fatalf("projection failed for point (%v,%v)", point.PX, point.PY)
				}
				residuals = append(residuals, math.Hypot(wx-point.X, wy-point.Y))
			}
			var sumSquares, maxResidual float64
			for _, residual := range residuals {
				sumSquares += residual * residual
				if residual > maxResidual {
					maxResidual = residual
				}
			}
			rmse := math.Sqrt(sumSquares / float64(len(residuals)))
			p95 := percentile(residuals, 0.95)
			within := rmse <= thresholds["rmse_m"] && maxResidual <= thresholds["max_m"] && p95 <= thresholds["p95_m"]
			if tc.ExpectFail {
				sawNegativeControl = true
				if within {
					t.Fatalf("negative control %s was not caught: rmse=%.3f max=%.3f p95=%.3f thresholds=%v", tc.ID, rmse, maxResidual, p95, thresholds)
				}
			} else if !within {
				t.Fatalf("%s exceeded thresholds: rmse=%.3f max=%.3f p95=%.3f thresholds=%v (%s)", tc.ID, rmse, maxResidual, p95, thresholds, source)
			}
			t.Logf("%s (%s): rmse=%.3f m max=%.3f m p95=%.3f m within=%v expect_fail=%v", tc.ID, source, rmse, maxResidual, p95, within, tc.ExpectFail)
			// Regression anchors for the clean / noisy / outlier cases.
			switch tc.ID {
			case "cam001-clean":
				if rmse > 0.05 {
					t.Fatalf("clean case should solve almost exactly, rmse=%.4f", rmse)
				}
			case "cam002-noisy":
				if rmse <= 0.02 || rmse > 0.6 {
					t.Fatalf("noisy case rmse out of expected range: %.4f", rmse)
				}
			case "cam003-outlier":
				if rmse <= 1.0 {
					t.Fatalf("outlier case should exceed 1m rmse, got %.4f", rmse)
				}
			}
		})
	}
	if !sawNegativeControl {
		t.Fatal("calibration cases must include an expect_fail negative control")
	}
}
