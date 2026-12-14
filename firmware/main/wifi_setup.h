#pragma once

/* Wi-Fi link and phone setup, shared by every board.
 *
 * wifi_setup owns the Wi-Fi driver: it loads the saved credentials, keeps the
 * station connected, and runs the phone setup (a WPA2 hotspot, a captive
 * portal page and a tiny DNS responder) when the panel has no Wi-Fi, cannot
 * join for a while after boot, or the user asks for it on screen.
 *
 * Nothing here touches LVGL. The UI polls wifi_setup_status(). */

#include <stdbool.h>
#include <stdint.h>

typedef enum {
    WIFI_SETUP_WHY_NONE = 0,
    WIFI_SETUP_WHY_NO_CREDENTIALS, /* nothing saved: setup until it works */
    WIFI_SETUP_WHY_JOIN_FAILED,    /* saved network not reachable after boot */
    WIFI_SETUP_WHY_REQUESTED,      /* long-press on the screen */
} wifi_setup_why_t;

typedef enum {
    WIFI_SETUP_PHASE_WAITING = 0, /* hotspot up, waiting for the phone */
    WIFI_SETUP_PHASE_TESTING,     /* trying the network the phone sent */
    WIFI_SETUP_PHASE_OK,          /* joined and saved; hotspot closes soon */
    WIFI_SETUP_PHASE_FAILED,      /* last try failed; still waiting */
} wifi_setup_phase_t;

typedef struct {
    bool sta_connected;
    bool has_credentials;
    char sta_ssid[33];        /* saved network (never the password) */
    bool portal;              /* setup hotspot running */
    wifi_setup_why_t why;
    wifi_setup_phase_t phase;
    char ap_ssid[33];         /* WeatherPanel-XXXX */
    char ap_pass[16];         /* random per setup session, shown on screen */
    char ap_ip[16];           /* 192.168.4.1 */
    int ap_clients;           /* phones joined to the hotspot */
    int seconds_left;         /* until a requested setup closes; 0 = no limit */
    char message[96];         /* one line for the screen and the page */
} wifi_setup_status_t;

/* Initialise NVS and Wi-Fi, load credentials and start joining. Returns at
 * once; a background task does the rest. Call once. */
void wifi_setup_start(void);

/* True while the station has an IP address. */
bool wifi_setup_connected(void);

/* Wait up to timeout_ms for an IP address. */
bool wifi_setup_wait_connected(uint32_t timeout_ms);

/* Copy the current state. Returns a counter that changes when it changes. */
uint32_t wifi_setup_status(wifi_setup_status_t *out);

/* False when the phone setup is compiled out (CONFIG_WEATHER_WIFI_SETUP=n). */
bool wifi_setup_supported(void);

/* Open the phone setup (on-screen request). */
void wifi_setup_open(void);

/* Close the phone setup. Ignored while the panel has no credentials. */
void wifi_setup_close(void);

/* Erase the saved network, disconnect and open the phone setup. */
void wifi_setup_forget(void);

/* Portal side (wifi_portal.c). Queue a network to try; false if busy. */
bool wifi_setup_submit(const char *ssid, const char *pass);
