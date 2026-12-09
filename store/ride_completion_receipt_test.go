package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"ride-backend/models"
	"ride-backend/store"
	"ride-backend/testutil"
)

func TestCompletionRecordsFirstRideBeforePayment(t *testing.T) {
	s, _, err := testutil.SetupTestStore()
	if err != nil {
		t.Fatal(err)
	}
	enableTestReferrals(t, s)
	referrer := verifiedPromoUser(t, s, models.RolePassenger)
	passenger := verifiedPromoUser(t, s, models.RolePassenger)
	code, err := s.GetOrCreateReferralCode(referrer.ID)
	if err != nil {
		t.Fatal(err)
	}
	referral, err := s.ApplyReferralCode(passenger.ID, code.Code)
	if err != nil {
		t.Fatal(err)
	}
	driver := promoUser(t, s, models.RoleDriver)
	prepareApprovedDriver(t, s, driver.ID)
	ctx := context.Background()
	promo := promoFixture()
	promo.FirstRideOnly = true
	promo.DiscountType = "fixed"
	promo.DiscountValue = 500
	promo.MinFare = 0
	if err := s.DB().Create(&promo).Error; err != nil {
		t.Fatal(err)
	}

	first := completeHail(t, s, ctx, passenger.ID, driver.ID, "first", 1000)
	var receipts int64
	if err := s.DB().Model(&models.RideCompletionReceipt{}).Where("passenger_id = ?", passenger.ID).Count(&receipts).Error; err != nil {
		t.Fatal(err)
	}
	if receipts != 1 {
		t.Fatalf("completion wrote %d receipts before payment", receipts)
	}
	if err := s.DB().First(referral, "id = ?", referral.ID).Error; err != nil {
		t.Fatal(err)
	}
	if referral.Status != "rejected" || referral.RejectReason != "minimum_fare_not_reached" {
		t.Fatalf("cheap first completion left referral %+v", referral)
	}

	second := completeHail(t, s, ctx, passenger.ID, driver.ID, "second", 5000)
	if _, err := s.ReservePromo(passenger.ID, promo.Code, second.Fare, second.ID); err == nil || err.Error() != "code is only valid for the first completed ride" {
		t.Fatal("later ride accepted a first-ride promo", err)
	}
	paid, err := s.InitiatePayment(passenger.ID, first.ID, "pay-first-ride", store.PayInput{Method: "cash", PromoCode: promo.Code})
	if err != nil {
		t.Fatal(err)
	}
	if paid.DiscountAmount != 500 || paid.Amount != first.Fare-500 || paid.Status != "succeeded" {
		t.Fatalf("first completed ride lost its promo: %+v", paid)
	}
	if _, err := s.InitiatePayment(passenger.ID, second.ID, "pay-second-ride", store.PayInput{Method: "cash", PromoCode: promo.Code}); err == nil {
		t.Fatal("second ride redeemed the first-ride promo")
	}
}

func prepareApprovedDriver(t *testing.T, s *store.Store, id string) {
	t.Helper()
	if _, err := s.UpdateDriverIdentifiers(id, models.DriverProfileInput{LicenceNumber: "LIC" + id, PlateNumber: "PL" + id, VehicleCardNumber: "VC" + id, VehicleType: "car"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	expires := now.Add(365 * 24 * time.Hour)
	for _, kind := range models.RequiredDocumentTypes {
		var expiry *time.Time
		if models.RequiresExpiry(kind) {
			expiry = &expires
		}
		if err := s.DB().Create(&models.DriverDocument{ID: uuid.NewString(), DriverID: id, Type: kind, FilePath: "private/test", Status: "approved", IsCurrent: true, ExpiresAt: expiry, CreatedAt: now}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DB().Model(&models.DriverProfile{}).Where("user_id = ?", id).Updates(map[string]any{"verification_status": models.Approved, "vehicle_type": "car", "is_online": true}).Error; err != nil {
		t.Fatal(err)
	}
}

func completeHail(t *testing.T, s *store.Store, ctx context.Context, passengerID, driverID, key string, fare int64) *models.Ride {
	t.Helper()
	if err := s.SetDriverAvailability(ctx, driverID, key+"-online", true); err != nil {
		t.Fatal(err)
	}
	if err := s.SetDriverLocation(ctx, driverID, key+"-location", -6.8, 39.2, 10); err != nil {
		t.Fatal(err)
	}
	input := models.CreateRideInput{Pickup: models.RidePoint{Lat: -6.8, Lng: 39.2, Address: "Pickup"}, Dropoff: models.RidePoint{Lat: -6.81, Lng: 39.2, Address: "Dropoff"}, VehicleType: "car"}
	ride, err := s.CreateRideRequest(ctx, passengerID, key+"-create", input, 1000, fare, 10, time.Minute)
	if err != nil || ride.Status != "offered" || ride.DriverID != driverID {
		t.Fatal("offer", ride, err)
	}
	if _, err = s.AcceptRide(ctx, driverID, ride.ID, key+"-accept"); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"arrived", "start", "complete"} {
		ride, err = s.TransitionRide(ctx, driverID, ride.ID, key+"-"+action, action, fare)
		if err != nil {
			t.Fatal(action, err)
		}
	}
	if ride.Status != "completed" {
		t.Fatalf("ride status %s", ride.Status)
	}
	return ride
}
