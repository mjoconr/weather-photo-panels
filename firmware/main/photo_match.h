#pragma once
/* Weather photo matching for the 7" panel (photo_match.c).
 *
 * Pure C, no ESP-IDF dependencies, so it is also built and tested on the host
 * (firmware/test/test_photo_match.c).
 *
 * galah tags each weather photo with a condition and a daypart
 * ("condition" and "daypart" in /api/v1/photos.json). Given the condition and
 * daypart the panel wants, photo_match_bucket() returns the photos to rotate
 * through, using the first fallback level that has any photo:
 *
 *   0 exact             same condition, same daypart
 *   1 nearest daypart   same condition, nearest daypart with the same light
 *                       (day or night)
 *   2 related condition a related condition at the same daypart, e.g.
 *                       storm -> rain -> overcast, fog -> overcast,
 *                       wind/dust -> partly cloudy, partly cloudy -> clear
 *   3 same daypart      any photo at the same daypart
 *   4 same light        any photo with the same light (other dayparts)
 *   5 any tagged        any tagged photo (only when no photo has the right
 *                       light, so a night photo by day or a day photo at night)
 *   6 cycling           no photo carries tags (an older galah, or a frame of
 *                       untagged photos): every photo, as before
 */
#include <stdbool.h>
#include <stdint.h>

enum {
    PM_COND_UNKNOWN = -1,
    PM_CLEAR,
    PM_PARTLY,
    PM_OVERCAST,
    PM_RAIN,
    PM_STORM,
    PM_FOG,
    PM_WIND,
    PM_COND_COUNT
};

enum { PM_DAWN, PM_MORNING, PM_MIDDAY, PM_GOLDEN, PM_DUSK, PM_NIGHT, PM_DAYPART_COUNT };

enum {
    PM_EXACT,
    PM_NEAREST_DAYPART,
    PM_RELATED,
    PM_SAME_DAYPART,
    PM_SAME_LIGHT,
    PM_ANY_TAGGED,
    PM_CYCLING,
    PM_LEVEL_COUNT
};

typedef struct {
    int8_t cond;    /* PM_CLEAR ... or PM_COND_UNKNOWN */
    int8_t daypart; /* PM_DAWN ... or -1 */
} pm_tag_t;

/* Parse a galah tag. Case, spaces, '-', '/' and '_' are ignored, so
 * "partly_cloudy", "Partly cloudy" and "partly-cloudy" all match. Unknown or
 * empty tags give PM_COND_UNKNOWN / -1. */
int pm_parse_condition(const char *s);
int pm_parse_daypart(const char *s);

const char *pm_condition_name(int cond); /* "partly cloudy", ... or "untagged" */
const char *pm_daypart_name(int daypart);
const char *pm_level_name(int level);

/* True when at least one photo has a known condition or daypart. */
bool pm_any_tagged(const pm_tag_t *tags, int n);

/* Fill out[0..return-1] with the indexes of the photos in the chosen bucket
 * (at most max). *level gets the PM_* level used. Returns 0 when n == 0. */
int photo_match_bucket(const pm_tag_t *tags, int n, int want_cond, int want_daypart, int *out, int max, int *level);
