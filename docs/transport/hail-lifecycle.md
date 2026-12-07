# Hail lifecycle and safety gates

A hail is a passenger-requested ride on `POST /api/v1/rides`. Shared trips use different routes and statuses (`waiting`, `in_progress`, `completed`, `cancelled`). This page is the hail status machine and the checks that read those statuses. Paths below are under `/api/v1`.

Mutating hail routes require `Idempotency-Key` of 8–100 characters. Replaying the same key and body returns the stored ride. SOS, trip share, and incident writes do not use that header. Repeating `POST /rides/{id}/share` creates another token.

## Status machine

Create stores `searching`, then offers one eligible driver or moves straight to `no_driver_found`. The event timeline also records `requested` at create time. `requested` is not the stored ride status.

| From | Action | Who | To |
| --- | --- | --- | --- |
| `offered`, unexpired, this driver | `POST /rides/{id}/accept` | Driver | `assigned`. The driver is set offline |
| `offered`, unexpired, this driver | `POST /rides/{id}/decline` | Driver | `searching`, then the next offer or `no_driver_found` |
| `offered` past `offer_expires_at` | Dispatch worker, or `GET /driver/offers` | Server | `searching` and the next offer, or `expired` when `created_at` is at least 15 minutes ago |
| `assigned` | `POST /rides/{id}/arrived` | Assigned driver | `driver_arrived` |
| `driver_arrived` | `POST /rides/{id}/start` | Assigned driver | `in_progress` |
| `in_progress` | `POST /rides/{id}/complete` | Assigned driver | `completed`. The server sets the fare |
| Any other pair | The arrived, start, or complete routes | Driver | `409` `Ride transition is not allowed from its current state` |

Accept and decline require the offer to still name that driver. A driver who is offline, or whose vehicle type does not match, gets `403`. A declined or expired driver is not offered that hail again.

`RIDE_OFFER_TIMEOUT_SECONDS` defaults to 30. `RIDE_SEARCH_RADIUS_KM` defaults to 10. A candidate must be online, approved, inside that radius, and have a driver location newer than five minutes. A block between the pair, a missing approval, or a failed wallet check skips the driver. The dispatch loop in the API process runs every five seconds and does not wait on `RUN_BACKGROUND_JOBS`. While that process is down, an offer stays until a driver lists offers or the process returns.

A passenger with any row in `requested`, `searching`, `offered`, `assigned`, `driver_arrived`, or `in_progress` cannot create another hail (`409` `Passenger already has an active ride`). A live shared seat returns `409` `Finish the shared ride first`. Accepting a hail while a shared trip is live returns `409` `Finish the active shared trip before accepting hail requests`.

## Cancellation

The body is `{"reason":"..."}` with 1–250 characters.

| Caller | Allowed stored statuses | Stored result |
| --- | --- | --- |
| Passenger | Anything except `in_progress` and the closed set below | `cancelled_by_passenger` |
| Driver on that hail | `offered`, `assigned`, `driver_arrived` | `cancelled_by_driver` |
| Support or admin `POST /admin/rides/{id}/cancel` | `requested`, `searching`, `offered`, `assigned`, `driver_arrived`, `in_progress` | `cancelled_by_admin`. The timeline event type is `cancelled_by_staff` |

App cancellation of `completed`, `cancelled_by_passenger`, `cancelled_by_driver`, `cancelled_by_admin`, `expired`, or `no_driver_found` returns `409` `Ride is already closed`. Any other app cancellation returns `409` `Ride cannot be cancelled in its current state`. Staff cancellation of a ride outside the active set returns `409` `Only an active ride can be cancelled`.

Staff reassignment is refused for `in_progress` with `409` `Only a ride awaiting or performing pickup can be reassigned`. The replacement driver must be online, the same vehicle type, free of another active hail or shared trip, and eligible for the passenger.

Completion copies the server fare onto the ride. When the hail has a percent snapshot from transport settings, that percent is assessed once. Without a snapshot, the newest matching commission rule is used, or 15 percent when no rule exists. Rounding is whole-shilling half-up. Cash collection is separate from that assessment.

## Three location calls

These are not interchangeable.

| Call | When it succeeds | Notes |
| --- | --- | --- |
| `POST /driver/location` | Driver is online, or has a hail in `assigned`, `driver_arrived`, or `in_progress` | Idempotency key required. Accuracy must be 0–100 meters. This is the dispatch pin |
| `GET /rides/{id}/driver-location` | Caller is a participant and status is `assigned`, `driver_arrived`, or `in_progress` | `204` when the stored point is missing or older than two minutes. Non-participants get `404` |
| `POST /rides/{id}/location` | Caller is that ride's driver and status is `in_progress` | Fraud trail. 30 points per rolling minute, then `429` `location rate limit` with `Retry-After: 2`. Also updates `last_lat` / `last_lng` on the ride. Rows older than 30 days are deleted by the fraud job |

`driver_arrived` still exposes the live pin. It does not accept the fraud-trail post.

## SOS, share, reports, and deletion

Hail SOS and trip share read only `assigned` and `in_progress`.

```json
{ "lat": -6.7667, "lng": 39.2451, "accuracy": 15, "silent": false }
```

Latitude is -90..90, longitude is -180..180, and accuracy is 0..100000. Non-finite values are rejected. `silent` is stored and does not change the status check.

| Call | Success statuses | Other hail statuses |
| --- | --- | --- |
| `POST /rides/{id}/sos` | `assigned`, `in_progress` | `409` `SOS requires an assigned or in-progress ride` |
| `POST /rides/{id}/share` | `assigned`, `in_progress` | `409` `only active rides can be shared` |
| Block or report against that ride | `assigned`, `in_progress`, `completed`, or the literal status `cancelled` | `403` `only people who shared a ride can be blocked or reported` |
| Account-deletion blocker `active_rides` | `assigned`, `in_progress` | `searching`, `offered`, and `driver_arrived` do not match this blocker |

`driver_arrived` is the curb state after arrive. SOS, trip share, blocks, reports, and the hail deletion blocker do not treat it as an active hail. Shared-trip deletion and unsettled transport fees use separate blockers.

Stored hail cancellations are `cancelled_by_passenger`, `cancelled_by_driver`, and `cancelled_by_admin`. They are not the status `cancelled`. Public `GET /share/{token}` hides a ride only when the status is exactly `cancelled` or `completed`, and then only for 30 minutes after `completed_at`. A hail cancelled by the passenger, driver, or staff does not take that branch. A completed hail does. Block and report use the same literal `cancelled` value, so a cancelled hail does not satisfy them and a completed hail does.

`POST /rides/{id}/sos` by the same user on a ride that already has their unresolved alert returns that alert. The body still has to be a valid location. Contacts with `notify_on_sos` are queued a share URL when the alert is first created. The token is 32 random bytes, hex-encoded (64 characters), stored as SHA-256, and expires 12 hours after creation. `expires_in` on the share response is `43200`. `contact_ids` on an explicit share is at most five, and each contact must belong to the caller with `notify_on_trip_share` true. `DELETE /rides/{id}/share` removes that caller's tokens for the ride.

`GET /share/{token}` is unauthenticated, `Cache-Control: no-store`, and limited to 60 requests per minute per IP. A short, unknown, or expired token is `404` `trip not found`. A hit returns driver first name, `vehicle_type`, plate, pickup text, dropoff text, ride status, and `last_driver_location` (`lat`, `lng`, `age_seconds`) when the ride has a point. It does not return the passenger, the PIN, or the fare.

Owner SOS routes after creation:

| Call | Behavior |
| --- | --- |
| `GET /sos/{id}` | Own alert only |
| `POST /sos/{id}/location` | Own unresolved alert. Body adds `speed` (zero or greater). 30 pings per minute, then `429` |
| `POST /sos/{id}/safe` | Within one minute of `created_at`, sets `false_alarm` and resolves. Later, records `user_reported_safe` and leaves the alert open |
| Any other `{action}` | `404` `unknown action` |

`SOS_FALSE_ALARM_THRESHOLD` defaults to 3. Reaching it opens an account flag `repeated_false_alarms`. It does not suspend the account. `SOS_LOCATION_RETENTION_DAYS` defaults to 30. The safety job deletes older SOS pings and clears coordinates on resolved alerts older than that.

Staff `POST /admin/sos/{id}/{action}` accepts `acknowledge`, `note`, `call-attempt`, `escalate`, and `resolve`. Resolve requires a note and one of `safe`, `police_contacted`, `medical`, `false_alarm`, `other`. A call attempt requires `who` of `driver`, `passenger`, or `emergency_contact`; `method` of `phone` or `sms`; and `result` of `answered`, `no_answer`, or `failed`. A claim held by someone else returns `409` unless the caller is an admin and sends `override: true`. The SSE stream emits the event type and alert id; detail is a separate authorized read.

`POST /incidents` requires a ride the caller participated in, at any stored status `RideForUser` can see. Categories are `accident`, `harassment`, `assault`, `theft`, `dangerous_driving`, `vehicle_issue`, and `other`. `assault` and `accident` are `high` and raise an existing open or in-review report on that pair and ride to high priority. Description is required, at most 4000 characters. `occurred_at` cannot be in the future.

Shared-trip SOS is `POST /shared-trips/{id}/sos` with the same location body. The caller must be the driver or hold a `held` or `confirmed` seat, and the trip must be `waiting` or `in_progress`. Otherwise the response is `409` with code `NO_ACTIVE_TRIP`. After that check, an existing unresolved SOS for the same user is returned instead of creating a second alert. That path does not attach a share token.

## Pitfalls

- Do not enable SOS or trip share on `driver_arrived`. The server rejects both with `409`.
- Do not compare hail rows to status `cancelled`. The stored values are `cancelled_by_passenger`, `cancelled_by_driver`, and `cancelled_by_admin`.
- A passenger can cancel at the curb. A passenger or driver cannot cancel after `in_progress`. Support can.
- `POST /driver/location`, `GET /rides/{id}/driver-location`, and `POST /rides/{id}/location` check different statuses. Sending the fraud trail during `assigned` or `driver_arrived` returns `403`.
- Offer expiry is the API process's five-second dispatch loop, plus any `GET /driver/offers`. `RUN_BACKGROUND_JOBS` does not gate it.
- The quote endpoint does not reserve a driver or a fare.
