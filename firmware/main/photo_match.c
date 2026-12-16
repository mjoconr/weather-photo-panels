/* Weather photo matching for the 7" panel (see photo_match.h). */
#include "photo_match.h"

#include <string.h>

static char norm_char(char c)
{
    if (c >= 'A' && c <= 'Z') {
        return (char)(c - 'A' + 'a');
    }
    return c;
}

/* Lower-case s into buf, dropping ' ', '-', '/' and '_'. */
static void normalise(const char *s, char *buf, size_t n)
{
    size_t l = 0;
    if (s != NULL) {
        for (; *s && l + 1 < n; ++s) {
            if (*s == ' ' || *s == '-' || *s == '/' || *s == '_') {
                continue;
            }
            buf[l++] = norm_char(*s);
        }
    }
    buf[l] = 0;
}

int pm_parse_condition(const char *s)
{
    static const struct {
        const char *key;
        int cond;
    } K[] = {
        {"clear", PM_CLEAR},         {"sunny", PM_CLEAR},          {"fine", PM_CLEAR},
        {"mainlyclear", PM_CLEAR},   {"partlycloudy", PM_PARTLY},  {"partly", PM_PARTLY},
        {"mostlysunny", PM_PARTLY},  {"fewclouds", PM_PARTLY},    {"overcast", PM_OVERCAST},
        {"cloudy", PM_OVERCAST},     {"mostlycloudy", PM_OVERCAST}, {"rain", PM_RAIN},
        {"showers", PM_RAIN},        {"shower", PM_RAIN},         {"drizzle", PM_RAIN},
        {"storm", PM_STORM},         {"storms", PM_STORM},        {"thunderstorm", PM_STORM},
        {"fog", PM_FOG},             {"mist", PM_FOG},            {"winddust", PM_WIND},
        {"wind", PM_WIND},           {"dust", PM_WIND},           {"windy", PM_WIND},
    };
    char b[40];
    normalise(s, b, sizeof(b));
    for (size_t i = 0; b[0] && i < sizeof(K) / sizeof(K[0]); ++i) {
        if (strcmp(b, K[i].key) == 0) {
            return K[i].cond;
        }
    }
    return PM_COND_UNKNOWN;
}

int pm_parse_daypart(const char *s)
{
    static const char *const D[PM_DAYPART_COUNT] = {"dawn", "morning", "midday", "golden", "dusk", "night"};
    char b[24];
    normalise(s, b, sizeof(b));
    if (strcmp(b, "goldenhour") == 0 || strcmp(b, "sunset") == 0) {
        return PM_GOLDEN;
    }
    for (int i = 0; b[0] && i < PM_DAYPART_COUNT; ++i) {
        if (strcmp(b, D[i]) == 0) {
            return i;
        }
    }
    return -1;
}

const char *pm_condition_name(int cond)
{
    static const char *const N[PM_COND_COUNT] = {"clear", "partly cloudy", "overcast", "rain", "storm", "fog", "wind/dust"};
    return cond >= 0 && cond < PM_COND_COUNT ? N[cond] : "untagged";
}

const char *pm_daypart_name(int daypart)
{
    static const char *const N[PM_DAYPART_COUNT] = {"dawn", "morning", "midday", "golden", "dusk", "night"};
    return daypart >= 0 && daypart < PM_DAYPART_COUNT ? N[daypart] : "?";
}

const char *pm_level_name(int level)
{
    static const char *const N[PM_LEVEL_COUNT] = {"exact",      "nearest daypart", "related condition", "same daypart",
                                                 "same light", "other light",     "cycling"};
    return level >= 0 && level < PM_LEVEL_COUNT ? N[level] : "?";
}

bool pm_any_tagged(const pm_tag_t *tags, int n)
{
    for (int i = 0; i < n; ++i) {
        if (tags[i].cond != PM_COND_UNKNOWN || tags[i].daypart >= 0) {
            return true;
        }
    }
    return false;
}

/* Related conditions, in the order they are tried (same daypart only). */
static int related(int cond, int *out)
{
    int k = 0;
    switch (cond) {
    case PM_STORM:
        out[k++] = PM_RAIN;
        out[k++] = PM_OVERCAST;
        break;
    case PM_RAIN:
        out[k++] = PM_OVERCAST;
        out[k++] = PM_STORM;
        break;
    case PM_FOG:
        out[k++] = PM_OVERCAST;
        out[k++] = PM_PARTLY;
        break;
    case PM_WIND:
        out[k++] = PM_PARTLY;
        out[k++] = PM_CLEAR;
        break;
    case PM_OVERCAST:
        out[k++] = PM_PARTLY;
        out[k++] = PM_FOG;
        break;
    case PM_PARTLY:
        out[k++] = PM_CLEAR;
        out[k++] = PM_OVERCAST;
        break;
    case PM_CLEAR:
        out[k++] = PM_PARTLY;
        break;
    default:
        break;
    }
    return k;
}

static int collect(const pm_tag_t *tags, int n, int *out, int max, bool (*keep)(const pm_tag_t *, int, int), int a, int b)
{
    int k = 0;
    for (int i = 0; i < n && k < max; ++i) {
        if (keep(&tags[i], a, b)) {
            out[k++] = i;
        }
    }
    return k;
}

static bool k_all(const pm_tag_t *t, int a, int b)
{
    (void)t;
    (void)a;
    (void)b;
    return true;
}

static bool k_exact(const pm_tag_t *t, int c, int d)
{
    return t->cond == c && t->daypart == d;
}

static bool k_cond_dp(const pm_tag_t *t, int c, int d)
{
    return t->cond == c && t->daypart == d;
}

static bool k_dp(const pm_tag_t *t, int d, int b)
{
    (void)b;
    return t->daypart == d;
}

static bool k_night(const pm_tag_t *t, int a, int b)
{
    (void)a;
    (void)b;
    return t->daypart == PM_NIGHT;
}

static bool k_day(const pm_tag_t *t, int a, int b)
{
    (void)a;
    (void)b;
    return t->daypart >= 0 && t->daypart != PM_NIGHT;
}

static bool k_tagged(const pm_tag_t *t, int a, int b)
{
    (void)a;
    (void)b;
    return t->cond != PM_COND_UNKNOWN || t->daypart >= 0;
}

static int dist_to_midday(int d)
{
    int x = d - PM_MIDDAY;
    return x < 0 ? -x : x;
}

int photo_match_bucket(const pm_tag_t *tags, int n, int want_cond, int want_daypart, int *out, int max, int *level)
{
    int lv = PM_CYCLING;
    int k = 0;
    if (n <= 0 || max <= 0) {
        if (level) {
            *level = PM_CYCLING;
        }
        return 0;
    }
    if (want_daypart < 0 || want_daypart >= PM_DAYPART_COUNT) {
        want_daypart = PM_MIDDAY;
    }
    const bool want_night = want_daypart == PM_NIGHT;

    if (!pm_any_tagged(tags, n)) {
        k = collect(tags, n, out, max, k_all, 0, 0);
        goto done;
    }

    if (want_cond >= 0 && want_cond < PM_COND_COUNT) {
        /* 0: exact */
        k = collect(tags, n, out, max, k_exact, want_cond, want_daypart);
        if (k > 0) {
            lv = PM_EXACT;
            goto done;
        }
        /* 1: same condition, nearest daypart with the same light */
        int best = -1, best_dist = 99, best_mid = 99;
        for (int d = 0; d < PM_DAYPART_COUNT; ++d) {
            if (d == want_daypart || (d == PM_NIGHT) != want_night) {
                continue;
            }
            bool any = false;
            for (int i = 0; i < n && !any; ++i) {
                any = tags[i].cond == want_cond && tags[i].daypart == d;
            }
            if (!any) {
                continue;
            }
            int dist = d > want_daypart ? d - want_daypart : want_daypart - d;
            int mid = dist_to_midday(d);
            if (dist < best_dist || (dist == best_dist && mid < best_mid)) {
                best = d;
                best_dist = dist;
                best_mid = mid;
            }
        }
        if (best >= 0) {
            k = collect(tags, n, out, max, k_cond_dp, want_cond, best);
            lv = PM_NEAREST_DAYPART;
            goto done;
        }
        /* 2: related condition at the same daypart */
        int rel[3];
        int nr = related(want_cond, rel);
        for (int r = 0; r < nr; ++r) {
            k = collect(tags, n, out, max, k_cond_dp, rel[r], want_daypart);
            if (k > 0) {
                lv = PM_RELATED;
                goto done;
            }
        }
    }

    /* 3: any photo at the same daypart */
    k = collect(tags, n, out, max, k_dp, want_daypart, 0);
    if (k > 0) {
        lv = PM_SAME_DAYPART;
        goto done;
    }
    /* 4: any photo with the same light */
    k = collect(tags, n, out, max, want_night ? k_night : k_day, 0, 0);
    if (k > 0) {
        lv = PM_SAME_LIGHT;
        goto done;
    }
    /* 5: any tagged photo (wrong light, nothing else exists) */
    k = collect(tags, n, out, max, k_tagged, 0, 0);
    if (k > 0) {
        lv = PM_ANY_TAGGED;
        goto done;
    }
    k = collect(tags, n, out, max, k_all, 0, 0);
done:
    if (level) {
        *level = lv;
    }
    return k;
}
