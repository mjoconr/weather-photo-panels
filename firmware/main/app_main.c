#include <inttypes.h>

#include "esp_chip_info.h"
#include "esp_flash.h"
#include "esp_log.h"
#if CONFIG_SPIRAM
#include "esp_psram.h"
#endif
#include "freertos/FreeRTOS.h"
#include "freertos/task.h"

static const char *TAG = "pineview";

void app_main(void)
{
    esp_chip_info_t chip;
    esp_chip_info(&chip);

    uint32_t flash_size = 0;
    esp_flash_get_size(NULL, &flash_size);

    uint32_t psram_size = 0;
#if CONFIG_SPIRAM
    psram_size = (uint32_t)esp_psram_get_size();
#endif

    ESP_LOGI(TAG, "Pineview weather firmware");
    ESP_LOGI(TAG, "chip=%d cores=%u revision=%u flash=%" PRIu32 " bytes psram=%" PRIu32 " bytes",
             chip.model, chip.cores, chip.revision, flash_size, psram_size);

    while (true) {
        vTaskDelay(pdMS_TO_TICKS(5000));
    }
}
