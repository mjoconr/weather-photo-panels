#include "moon.h"

#include <math.h>
#include <stdlib.h>

#define MOON_PI 3.14159265358979323846

double moon_phase_at(time_t now)
{
    if (now <= 1700000000) {
        return -1.0;
    }
    double jd = (double)now / 86400.0 + 2440587.5;
    double phase = fmod((jd - 2451550.1) / 29.530588853, 1.0);
    if (phase < 0.0) {
        phase += 1.0;
    }
    return phase;
}

const char *moon_phase_name(float phase)
{
    static const char *name[] = {
        "New", "Waxing crescent", "First quarter", "Waxing gibbous",
        "Full", "Waning gibbous", "Last quarter", "Waning crescent",
    };
    int bin = (int)(phase * 8.0f + 0.5f) % 8;
    if (bin < 0) {
        bin += 8;
    }
    return name[bin];
}

int moon_illumination(float phase)
{
    double lit = (1.0 - cos(phase * 2.0 * MOON_PI)) / 2.0;
    int pct = (int)(lit * 100.0 + 0.5);
    return pct < 0 ? 0 : pct > 100 ? 100 : pct;
}

/* Disc test and lit test for pixel (x, y), as on the 4.3" console. */
static void moon_pixel(int px, float phase, int x, int y, bool *inside, bool *lit)
{
    float nx = (x + 0.5f - px / 2.0f) / (px / 2.0f - 1.0f);
    float ny = (y + 0.5f - px / 2.0f) / (px / 2.0f - 1.0f);
    /* Southern sky: a waxing moon is bright on the left. */
    nx = -nx;
    *inside = nx * nx + ny * ny <= 1.0f;
    float edge = *inside ? sqrtf(1.0f - ny * ny) : 0;
    float k = cosf(phase * 2.0f * (float)MOON_PI);
    *lit = phase < 0.5f ? nx > k * edge : nx < -k * edge;
}

void moon_paint_rgb565(uint16_t *out, int px, float phase, uint16_t bg)
{
    uint16_t dark = lv_color_to_u16(lv_color_hex(0x3a4656));
    uint16_t light = lv_color_to_u16(lv_color_hex(0xf4f0dc));
    for (int y = 0; y < px; y++) {
        for (int x = 0; x < px; x++) {
            bool inside, on;
            moon_pixel(px, phase, x, y, &inside, &on);
            out[y * px + x] = inside ? (on ? light : dark) : bg;
        }
    }
}

void moon_paint(uint8_t *argb, int px, float phase, bool bg_opaque, uint32_t bg)
{
    const int ss = 4; /* 4x4 samples per pixel for a smooth rim */
    for (int y = 0; y < px; y++) {
        for (int x = 0; x < px; x++) {
            float lit_n = 0, dark_n = 0;
            for (int sy = 0; sy < ss; sy++) {
                for (int sx = 0; sx < ss; sx++) {
                    /* sample positions in pixel units, mapped back through moon_pixel's grid */
                    float fx = x + (sx + 0.5f) / ss, fy = y + (sy + 0.5f) / ss;
                    float nx = (fx - px / 2.0f) / (px / 2.0f - 1.0f);
                    float ny = (fy - px / 2.0f) / (px / 2.0f - 1.0f);
                    nx = -nx;
                    if (nx * nx + ny * ny > 1.0f) {
                        continue;
                    }
                    float k = cosf(phase * 2.0f * (float)MOON_PI);
                    float edge = sqrtf(1.0f - ny * ny);
                    bool on = phase < 0.5f ? nx > k * edge : nx < -k * edge;
                    if (on) {
                        lit_n++;
                    } else {
                        dark_n++;
                    }
                }
            }
            float n = (float)(ss * ss);
            float cov = (lit_n + dark_n) / n;
            float lr = lit_n + dark_n > 0 ? lit_n / (lit_n + dark_n) : 0;
            float rgb[3];
            const float lit_c[3] = {0xf4, 0xf0, 0xdc}, dark_c[3] = {0x3a, 0x46, 0x56};
            for (int c = 0; c < 3; c++) {
                rgb[c] = lit_c[c] * lr + dark_c[c] * (1 - lr);
            }
            float alpha = 255;
            if (bg_opaque) {
                float bgc[3] = {(float)((bg >> 16) & 0xff), (float)((bg >> 8) & 0xff), (float)(bg & 0xff)};
                for (int c = 0; c < 3; c++) {
                    rgb[c] = rgb[c] * cov + bgc[c] * (1 - cov);
                }
            } else {
                alpha = cov * 255.0f;
            }
            uint8_t *p = argb + ((size_t)y * px + x) * 4;
            p[0] = (uint8_t)(rgb[2] + 0.5f); /* LVGL ARGB8888 is stored B, G, R, A */
            p[1] = (uint8_t)(rgb[1] + 0.5f);
            p[2] = (uint8_t)(rgb[0] + 0.5f);
            p[3] = (uint8_t)(alpha + 0.5f);
        }
    }
}
