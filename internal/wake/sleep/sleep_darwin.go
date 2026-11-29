package sleep

/*
#cgo LDFLAGS: -framework IOKit -framework CoreFoundation
#include <IOKit/IOMessage.h>
#include <IOKit/pwr_mgt/IOPMLib.h>
#include <dispatch/dispatch.h>
#include <os/lock.h>
#include <stdint.h>
#include <stdlib.h>
#include <time.h>

typedef struct {
	// Odd after a sleep notification; even initially or after wake completes.
	uint64_t generation;
	uint64_t woke_at_ns;
} wake_state;

typedef struct {
	io_connect_t root;
	io_object_t registration;
	IONotificationPortRef port;
	dispatch_queue_t queue;
	os_unfair_lock lock;
	wake_state state;
} wake_power;

static void on_power(void *ref, io_service_t service, natural_t message, void *argument) {
	wake_power *power = ref;
	switch (message) {
	case kIOMessageCanSystemSleep:
		// Allow sleep; this monitor neither prevents sleep nor wakes the system.
		IOAllowPowerChange(power->root, (long)argument);
		break;
	case kIOMessageSystemWillSleep:
		os_unfair_lock_lock(&power->lock);
		if ((power->state.generation & 1) == 0) power->state.generation++;
		os_unfair_lock_unlock(&power->lock);
		IOAllowPowerChange(power->root, (long)argument);
		break;
	case kIOMessageSystemHasPoweredOn: {
		uint64_t now = clock_gettime_nsec_np(CLOCK_REALTIME);
		os_unfair_lock_lock(&power->lock);
		power->state.woke_at_ns = now;
		// Advance to a new even generation even if the sleep notification was missed.
		power->state.generation += (power->state.generation & 1) ? 1 : 2;
		os_unfair_lock_unlock(&power->lock);
		break;
	}
	}
}

static wake_power *open_power(void) {
	wake_power *power = calloc(1, sizeof(*power));
	if (!power) return NULL;
	power->lock = OS_UNFAIR_LOCK_INIT;
	power->root = IORegisterForSystemPower(power, &power->port, on_power, &power->registration);
	if (!power->root) {
		if (power->port) IONotificationPortDestroy(power->port);
		free(power);
		return NULL;
	}
	// Callbacks run serially; the state lock synchronizes them with Go sampling.
	power->queue = dispatch_queue_create("local.agent-wake.power", DISPATCH_QUEUE_SERIAL);
	IONotificationPortSetDispatchQueue(power->port, power->queue);
	return power;
}

static void noop(void *ref) {}

static void close_power(wake_power *power) {
	IONotificationPortSetDispatchQueue(power->port, NULL);
	// Drain queued callbacks before freeing the state they access.
	dispatch_sync_f(power->queue, NULL, noop);
	IODeregisterForSystemPower(&power->registration);
	IOServiceClose(power->root);
	IONotificationPortDestroy(power->port);
	dispatch_release(power->queue);
	free(power);
}

static wake_state power_state(wake_power *power) {
	if (!power) return (wake_state){0};
	os_unfair_lock_lock(&power->lock);
	wake_state state = power->state;
	os_unfair_lock_unlock(&power->lock);
	return state;
}

static int64_t sleep_gap(void) {
	// UPTIME_RAW excludes sleep; MONOTONIC_RAW includes it. Their gap estimates total sleep time.
	for (int i = 0; i < 4; i++) {
		uint64_t before = clock_gettime_nsec_np(CLOCK_UPTIME_RAW);
		uint64_t continuous = clock_gettime_nsec_np(CLOCK_MONOTONIC_RAW);
		uint64_t after = clock_gettime_nsec_np(CLOCK_UPTIME_RAW);
		// Bracket the clock reads with UPTIME to keep the sampling span below 1ms.
		if (after - before < 1000000) return (int64_t)(continuous - after);
	}
	// All four attempts were unreliable; this sentinel matches Go's math.MinInt64.
	return INT64_MIN;
}
*/
import "C"

import "time"

// Monitor samples macOS sleep clocks and owns the native power subscription.
type Monitor struct {
	native *C.wake_power // Native subscription handle, when registered.
}

// Open registers native power notifications; clock-gap detection remains available if registration fails.
func Open() Monitor { return Monitor{C.open_power()} }

func (p Monitor) Registered() bool { return p.native != nil }

func (p Monitor) Close() {
	if p.Registered() {
		C.close_power(p.native)
	}
}

// Sample returns the clock gap and wake information from the same power state generation.
// Invalid clock samples retain the Gap sentinel so the scheduler can skip the tick.
func (p Monitor) Sample() Sample {
	for {
		before := C.power_state(p.native)
		gap := time.Duration(C.sleep_gap())
		after := C.power_state(p.native)
		// Retry across power transitions to avoid mixing data from different generations.
		if before.generation == after.generation {
			sample := Sample{Gap: gap, Generation: uint64(after.generation), Native: p.Registered()}
			if after.woke_at_ns != 0 {
				sample.WokeAt = time.Unix(0, int64(after.woke_at_ns)).UTC()
			}
			return sample
		}
	}
}
