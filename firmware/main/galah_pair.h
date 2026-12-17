#pragma once

/* The panel's galah token and phone-scan pairing (galah_pair.c).
 *
 * Token used for every galah call (photos and firmware updates):
 *   1. the panel's own token, saved in NVS when the panel was paired;
 *   2. otherwise GALAH_FRAME_TOKEN from wifi_secret.h (the frame's shared
 *      token), so panels flashed before pairing keep working.
 * Once a panel has its own token the shared one is not used any more.
 *
 * Pairing: the panel asks galah for a code (POST /api/v1/pair/request) and
 * shows galah's approve link as a QR code. Scanning it on a phone on the home
 * network opens galah's admin page, where the panel is approved for a frame.
 * The panel polls (POST /api/v1/pair/poll) every few seconds and saves the
 * token it gets once. Pairing starts by itself when GALAH_URL is set and the
 * panel has no token, when galah refuses the token (HTTP 401, e.g. revoked),
 * or on request (Wi-Fi dialog or the setup hotspot page).
 *
 * The token is never logged. */

#include <stdbool.h>
#include <stddef.h>
#include <stdint.h>

typedef enum {
    GALAH_PAIR_OFF = 0,  /* no pairing screen */
    GALAH_PAIR_STARTING, /* waiting for Wi-Fi or for galah's code */
    GALAH_PAIR_WAITING,  /* code shown, waiting for approval */
    GALAH_PAIR_PAIRED,   /* approved; the screen closes in a moment */
    GALAH_PAIR_RETRY,    /* rejected, expired or galah unreachable; retrying */
} galah_pair_phase_t;

typedef enum {
    GALAH_TOKEN_NONE = 0,
    GALAH_TOKEN_PANEL, /* the panel's own (paired) token */
    GALAH_TOKEN_FRAME, /* the shared frame token from wifi_secret.h */
} galah_token_kind_t;

typedef struct {
    galah_pair_phase_t phase;
    char user_code[16];    /* e.g. ABCD-EFGH, "" while there is none */
    char approve_url[200]; /* shown as the QR code */
    char message[96];      /* status line */
    galah_token_kind_t token; /* the token galah calls use now */
} galah_pair_status_t;

/* GALAH_URL is set in wifi_secret.h. */
bool galah_configured(void);

/* GALAH_URL without a trailing slash ("" when unset). */
const char *galah_base_url(void);

/* Writes "Bearer <token>" for the token to use now. False when there is none
 * (then skip the call). Keep the buffer private and wipe it after use. */
bool galah_auth_header(char *out, size_t n);

/* Which token galah calls use now. */
galah_token_kind_t galah_token_kind(void);

/* Call when galah answers 401: the token in use is ignored from now on and
 * pairing starts (once; there are no further galah calls until it is paired). */
void galah_token_refused(void);

/* Save a new panel token to NVS / remove it (unpair). */
bool galah_token_save(const char *token);
void galah_token_clear(void);

/* Called (from the pairing task) after a new token is saved. Up to 4. */
void galah_on_token_change(void (*cb)(void));

/* Load the token and start the pairing task. Call once, after Wi-Fi (NVS). */
void galah_pair_start(void);

/* Open pairing now (re-pair). from_portal: close the setup hotspot first. */
void galah_pair_request(bool from_portal);

/* Close the pairing screen / get a fresh code. */
void galah_pair_cancel(void);
void galah_pair_new_code(void);

/* Copy the current state. Returns a counter that changes when it changes. */
uint32_t galah_pair_status(galah_pair_status_t *out);
