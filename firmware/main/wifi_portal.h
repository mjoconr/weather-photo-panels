#pragma once

/* Captive portal for the Wi-Fi setup hotspot: esp_http_server serving one
 * page plus a DNS responder that answers every name with the hotspot
 * address. Internal to wifi_setup.c. */

#include <stdbool.h>
#include <stdint.h>

#include "esp_err.h"
#include "esp_wifi_types.h"

/* ap_ip is the hotspot address in network byte order (esp_ip4_addr_t.addr). */
esp_err_t wifi_portal_start(uint32_t ap_ip);
void wifi_portal_stop(void);

/* Implemented in wifi_setup.c for the portal. Fills out[] with up to max
 * networks, strongest first, one entry per name. Sets *busy when the radio
 * could not scan right now and the list is from the last scan. */
int wifi_setup_scan(wifi_ap_record_t *out, int max, bool *busy);
