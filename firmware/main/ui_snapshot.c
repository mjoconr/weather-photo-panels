/* Debug aid, built only with WEATHER_SNAPSHOT=1 (see boards/jc1060p470/README.md):
 * dumps the screen as hex over the console so a script can rebuild a PNG.
 * Format: "SNAPBEGIN seq w h stride", hex lines of the RGB565 buffer, "SNAPEND". */
#include <stdio.h>

#include "freertos/FreeRTOS.h"
#include "freertos/task.h"
#include "lvgl.h"

void ui_snapshot_dump(int seq)
{
    lv_draw_buf_t *b = lv_snapshot_take(lv_screen_active(), LV_COLOR_FORMAT_RGB565);
    if (!b) {
        printf("SNAPFAIL %d\n", seq);
        return;
    }
    /* Dialogs and the Wi-Fi setup view live on the top layer, which a screen
     * snapshot leaves out: blend it in. */
    lv_obj_t *top = lv_layer_top();
    if (lv_obj_get_child_count(top) > 0) {
        lv_draw_buf_t *t = lv_snapshot_take(top, LV_COLOR_FORMAT_ARGB8888);
        if (t) {
            int w = t->header.w < b->header.w ? t->header.w : b->header.w;
            int h = t->header.h < b->header.h ? t->header.h : b->header.h;
            for (int y = 0; y < h; ++y) {
                const uint8_t *s = t->data + (size_t)y * t->header.stride;
                uint16_t *d = (uint16_t *)(b->data + (size_t)y * b->header.stride);
                for (int x = 0; x < w; ++x, s += 4) {
                    unsigned a = s[3];
                    if (a == 0) {
                        continue;
                    }
                    unsigned v = d[x];
                    unsigned r = ((v >> 11) & 31) * 255 / 31, g = ((v >> 5) & 63) * 255 / 63, bl = (v & 31) * 255 / 31;
                    r = (s[2] * a + r * (255 - a)) / 255;
                    g = (s[1] * a + g * (255 - a)) / 255;
                    bl = (s[0] * a + bl * (255 - a)) / 255;
                    d[x] = (uint16_t)(((r >> 3) << 11) | ((g >> 2) << 5) | (bl >> 3));
                }
            }
            lv_draw_buf_destroy(t);
        }
    }
    static const char hex[] = "0123456789abcdef";
    const uint8_t *p = b->data;
    size_t n = (size_t)b->header.stride * b->header.h;
    printf("SNAPBEGIN %d %d %d %d\n", seq, (int)b->header.w, (int)b->header.h, (int)b->header.stride);
    char line[1032];
    for (size_t i = 0; i < n; i += 512) {
        size_t m = n - i < 512 ? n - i : 512;
        /* "S<index> <hex>": the reader places each line by its index, so a log line
         * that lands in the middle of the dump only costs one stripe. */
        int k = snprintf(line, 8, "S%05u ", (unsigned)(i / 512));
        for (size_t j = 0; j < m; ++j) {
            line[k + 2 * j] = hex[p[i + j] >> 4];
            line[k + 2 * j + 1] = hex[p[i + j] & 15];
        }
        line[k + 2 * m] = 0;
        puts(line);
        if ((i / 512) % 4 == 3) {
            vTaskDelay(2); /* let the idle task and the USB console drain */
        }
    }
    printf("SNAPEND\n");
    lv_draw_buf_destroy(b);
}

