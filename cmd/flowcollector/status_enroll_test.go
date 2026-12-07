package main

import "testing"

func TestStatus_ShowsEnrollmentCounters(t *testing.T) {
	tc := newTestCollector(t)
	f := newEnrollFixture(t)
	f.post("tok", csrPEM(t)) // ok
	f.post("tok", csrPEM(t)) // rate limited
	f.post("", []byte("x"))  // unauthenticated
	tc.enroll = f.e

	var status struct {
		Enrollment struct {
			OK      uint64            `json:"ok"`
			Refused map[string]uint64 `json:"refused"`
		} `json:"enrollment"`
	}
	get(t, tc.routes(), "/v1/status", &status)
	if status.Enrollment.OK != 1 || status.Enrollment.Refused["rateLimited"] != 1 || status.Enrollment.Refused["unauthenticated"] != 1 {
		t.Errorf("enrollment = %+v", status.Enrollment)
	}
}

func TestStatus_NoEnrollmentInAddressMode(t *testing.T) {
	tc := newTestCollector(t)
	var status map[string]any
	get(t, tc.routes(), "/v1/status", &status)
	if _, ok := status["enrollment"]; ok {
		t.Error("status has an enrollment section with no enroller")
	}
}
