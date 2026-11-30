# Shared trips

Driver-published shared trips are a separate lifecycle from hailed rides (`POST /api/v1/rides`). Cash seat prices go to the driver. The platform fee is a fixed whole-TZS amount chosen by an administrator, snapshotted onto the trip at publication, and assessed once when the driver completes the trip. Operational rollout, workers, and rollback are in [rollout.md](rollout.md). Field schemas are also in `docs/api/openapi.yaml` (`SharedView`, `SharedPublish`, `SharedAction`).

All paths below are under `/api/v1`. App routes require an app JWT for a passenger or driver. Staff routes require a staff JWT. Mutating trip commands require `Idempotency-Key` of 8–100 characters. Responses set `Cache-Control: no-store`. Money fields are whole Tanzanian shillings. `created`, `deadline`, `expires`, `server_time`, and event `at` are Unix seconds.

`driver_id` and `passenger_id` are omitted from app JSON. A passenger learns the driver from `driver_name` and `driver_rating`. A driver learns passengers from `passenger_names`, keyed by seat id. The six-digit pickup `pin` is returned only to the passenger who holds that seat, and only while the seat status is `held`.

## Settings

| Method | Path | Who |
| --- | --- | --- |
| GET | `/transport/settings` | Passenger or driver |
| GET | `/admin/transport/settings` | Support or admin |
| PUT | `/admin/transport/settings` | Admin |

PUT body requires `enabled`, `shared_fee`, `hail_percent`, and `version`. `shared_fee` is an integer from 500 to 1000 inclusive. `hail_percent` is an integer from 0 to 100. Send the `version` from the last GET. A stale version returns `409` with `Settings changed. Reload before saving.` The stored version increments on success. `reason` is optional, defaults to `Transport fee configuration updated`, and is at most 250 characters. Support receives `403` on PUT.

While `enabled` is false, publication returns `409` `SHARING_DISABLED` (`Ride sharing is closed`). Nearby discovery returns `{"trips":[]}` instead of an error. Existing trips can still be read, released, verified, started, completed, and supported.

## Publication

`POST /shared-trips` is driver-only and returns `200` with the trip view.

```json
{
  "pickup": {"lat": -6.94, "lng": 39.19, "address": "Mbande"},
  "dropoff": {"lat": -6.82, "lng": 39.28, "address": "Gerezani"},
  "capacity": 3,
  "seats": 2,
  "price": 1500,
  "wait_minutes": 15
}
```

Constraints:

- Pickup and dropoff need a latitude, longitude, and address of 1–250 characters. The points must be at least 50 meters apart.
- `capacity` is 1–100 and must equal the passenger seats already stored on the approved vehicle. `seats` is how many of those seats are offered, from 1 through `capacity`.
- `price` is the per-seat cash fare, at least 1. `wait_minutes` is 6–180. The waiting deadline is that many minutes after publication.
- The vehicle type must be `bajaji`, `car`, `sedan`, `suv`, `van`, `minivan`, `hatchback`, `standard`, `comfort`, or `xl`. A boda cannot publish a shared trip.
- The driver must be approved and financially eligible. An outstanding transport receivable returns `403` `TRANSPORT_FEE_OUTSTANDING`. A wallet below the configured negative floor returns `403` with `cash limit reached` and code `CASH_LIMIT_REACHED`.
- Publication fails with `409` `Finish your current shared trip first` or `Finish your current hailed ride first` when the other commitment is still active. A successful publish marks the driver offline.

`price` is not the platform fee. The fee copied onto the trip is `shared_fee` from the current settings, and `fee_version` records that settings version.

## Discovery and detail

`GET /shared-trips` returns `{"trips":[...]}`. There is no total count. `limit` is 1–100 (default 50) and `offset` is zero or greater.

| `scope` | Who | Result |
| --- | --- | --- |
| `nearby` (default) | Passenger | Waiting trips with at least five minutes before the deadline, a free seat, an approved active driver, and no block between the passenger and driver |
| `mine` | Driver or passenger | Trips the driver published, or trips where this passenger has any seat row |
| `staff` | Staff, on `/admin/shared-trips` | All trips. An app token that asks for `staff` receives `403` |

Nearby requires `lat` and `lng`. `radius_km` defaults to 10 and must be greater than 0 and at most 50. A driver who omits `scope` is treated as nearby and receives `400` `Choose a pickup area within 50 km`. Pass `scope=mine`.

`GET /shared-trips/:id` returns one view. Any passenger or driver may read a trip that is still `waiting`. After it leaves `waiting`, only the publishing driver or a passenger with a seat row can read it; everyone else receives `404`. A malformed id is `404`.

Useful view fields, in addition to the trip itself:

| Field | Meaning |
| --- | --- |
| `available` | Offered seats minus live holds and confirmed seats. Zero unless the trip is `waiting` and at least five minutes remain before `deadline` |
| `held`, `confirmed` | Live hold count and confirmed-or-completed count |
| `my_seat` | This passenger's seat, when they have one |
| `pin` | This passenger's pickup code while their seat is `held` |
| `manifest` | Driver or staff only. Seats in `held`, `confirmed`, or `completed` |
| `receipt` | Driver, staff, or a passenger with a seat, once an assessment exists |
| `server_time` | Server clock used for hold and deadline comparisons |

## Seat and trip commands

`POST /shared-trips/:id/:action` returns the updated view. Replay the same key and body to recover an uncertain response. Reusing a key with a different body returns `409` `This key was used for another request`. A rejected pickup code is stored against that key: retrying the same key returns `409` `INVALID_PICKUP_CODE` even if the new body is correct. Use a new key after a rejected code.

| Action | Caller | Body | When it succeeds |
| --- | --- | --- | --- |
| `reserve` | Passenger | Empty object is enough | Sharing is on, `available` is at least 1, and this passenger has no live hail or shared seat. Creates a `held` seat that expires in five minutes |
| `release` | Passenger | Empty object | Trip is `waiting` and this passenger has a `held` or `confirmed` seat. Sets that seat to `cancelled` |
| `verify` | Trip driver | `seat_id`, `pin` | Trip is `waiting` and that seat is still `held`. Confirms the seat |
| `start` | Trip driver | Empty object | Trip is `waiting`, at least one seat is confirmed, and no seat is still `held` |
| `cancel` | Trip driver | Optional `reason`, at most 250 characters | Trip is `waiting`. Cancels the trip and its held or confirmed seats |
| `complete` | Trip driver | Empty object | Trip is `in_progress`. Marks confirmed seats `completed` and writes one assessment |

Unknown actions return `404` `Unknown trip action`. A passenger who calls `start`, `cancel`, `complete`, or `verify` receives `404` `Trip not found`, as does a driver who is not the publisher. A driver who calls `reserve` or `release` receives `403` `Passenger account required`. `verify` rejects a non-UUID `seat_id` with `400` before the code is checked.

Five seat creations by the same passenger in 60 seconds return `429` `RESERVATION_RATE_LIMIT` (`Wait before reserving another seat`). This limiter does not set `Retry-After`. Five wrong codes on one hold set that seat to `released`.

Coded conflicts:

| Code | Message |
| --- | --- |
| `SEAT_UNAVAILABLE` | Booking has closed or the trip is full |
| `COMMITMENT_CONFLICT` | You already have an active seat, or finish the hailed ride first |
| `NO_ACTIVE_SEAT` | There is no active seat to release |
| `HOLD_EXPIRED` | Seat hold has ended |
| `INVALID_PICKUP_CODE` | Pickup code was rejected |
| `DEPARTURE_NOT_READY` | Confirm passengers and resolve live holds before departure |
| `TRIP_NOT_WAITING` | Only waiting trips can be cancelled |
| `TRIP_NOT_STARTED` | Start the trip before completing it |

Trip status values used by this flow are `waiting`, `in_progress`, `completed`, `cancelled`, and `expired`. An empty waiting trip expires at `deadline`. Confirmed passengers keep the trip waiting until the driver starts or cancels it. Seat status values include `held`, `confirmed`, `completed`, `cancelled`, `expired`, and `released`.

A passenger cannot reserve when fewer than five minutes remain, because `available` becomes 0. A `wait_minutes` of 6 therefore has about one minute of bookable time. Holds themselves last five minutes, so a hold must fit before that booking cutoff.

## Live updates and location

`GET /transport/watch` is a long poll of at most 1.5 seconds, limited to 120 requests per user per minute. Over the limit the response is `429` `request limit reached` with `Retry-After`.

Query `after` (default `0`) is the last event id the client applied. Optional `trip_id` watches one trip and requires the caller to be its driver or to have a seat. Without `trip_id`, `lat` and `lng` are required and `radius_km` defaults to 10 (maximum 50). The body is:

```json
{"cursor": 41, "events": [{"id": 41, "trip_id": "...", "version": 3, "type": "seat_reservation.created", "at": 1764000000}], "reset": false, "server_time": 1764000001}
```

Events are invalidations, not snapshots. They omit the actor and any cancellation reason. Keep `cursor`, discard a local cursor when `reset` is true, and refetch `GET /shared-trips/:id` or the nearby list after an event. `reset` is also true when `after` is past the current log revision. A single read scans at most 200 events and does not skip ids that were filtered out.

`GET /shared-trips/:id/driver-location` returns the driver point when accuracy is at most 100 meters and `updated_at` is within two minutes. The caller must be the driver or a passenger with a `held` or `confirmed` seat. A stale or missing point, or a trip that is no longer `waiting` or `in_progress`, returns `204`. Anyone else receives `404`.

`GET /driver/rides/current` returns the driver's hailed ride in `assigned`, `driver_arrived`, or `in_progress`, or `204` when there is none. It does not return a shared trip; use `scope=mine` for that.

Going online for hail while a shared trip is still active returns `409` `COMMITMENT_CONFLICT` (`Finish the active shared trip before accepting hail requests`). Creating a hail while this passenger has a live shared seat returns `409` `Finish the shared ride first`.

## Rating and SOS

`POST /shared-trips/:id/rating` requires a `completed` trip. Body is `{"score":5,"comment":"Good shared trip"}`. `score` is 1–5 and `comment` is at most 2000 characters.

A passenger rates the driver. A driver rates one completed seat and must send that `seat_id`. The same score and comment again returns the existing rating. A different score or comment returns `409` `This shared trip participant was already rated`. Rating before completion returns `409` `TRIP_NOT_COMPLETED`.

`POST /shared-trips/:id/sos` requires a `waiting` or `in_progress` trip and a `held` or `confirmed` seat (the driver may trigger it too). Body includes `lat`, `lng`, and `accuracy` within the normal safety coordinate checks. If this user already has an unresolved SOS alert, the call returns that alert.

## Staff

| Method | Path | Who |
| --- | --- | --- |
| GET | `/admin/shared-trips` | Support or admin. Same list handler with staff scope |
| GET | `/admin/shared-trips/:id` | Support or admin. `{"trip":{...},"timeline":[...]}`. Timeline rows include `id`, `version`, `type`, `actor_id`, `reason`, and `at`. App polls do not include `reason` |
| POST | `/admin/shared-trips/:id/cancel` | Admin. Body `{"reason":"..."}` is required, 1–250 characters. Only a waiting trip. Returns `204`. Cancelling an already cancelled trip is a no-op |
| GET | `/admin/transport/assessments` | Support or admin. Optional `status`. `limit` 1–200 (default 50) and `offset`. Body is `{"assessments":[...],"total":n}` |

Completion writes one `shared` assessment: `gross` is seat price times confirmed passengers, `fee` is the snapshotted trip fee, and `net` is gross minus fee. The fee is not reduced when the cash total is smaller than the fee. The assessment starts as `receivable`. Collection then debits the driver wallet when the wallet is active and the debit stays within the configured negative floor, and the status becomes `wallet_debited`. A frozen or short wallet leaves the trip `completed` and the assessment `receivable`. Do not edit the ledger row. Use the wallet adjustment and collection path described in [rollout.md](rollout.md).
