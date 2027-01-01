/* p4_radar.h: HLK-LD2410B-P presence radar on the 7" J5 UART1 header. */
#pragma once

#include <stdbool.h>
#include <stdint.h>

typedef struct {
    uint8_t state;        /* 0 none, 1 moving, 2 static, 3 moving + static */
    uint16_t moving_cm;
    uint8_t moving_energy; /* 0..100 */
    uint16_t static_cm;
    uint8_t static_energy; /* 0..100 */
    uint16_t detect_cm;
} p4_radar_reading_t;

/* Starts listening on UART1 (TX GPIO26, RX GPIO27, 256000 8N1); no-op if
 * already started or on boards that do not call it. */
void p4_radar_start(void);

/* Latest frame when one arrived within the last 5 s. Any pointer may be NULL. */
bool p4_radar_get(p4_radar_reading_t *out);
