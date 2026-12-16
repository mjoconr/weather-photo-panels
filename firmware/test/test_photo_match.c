/* Host tests for firmware/main/photo_match.c:
 *   cc -Wall -Wextra -I firmware/main -o /tmp/test_photo_match \
 *      firmware/main/photo_match.c firmware/test/test_photo_match.c && /tmp/test_photo_match
 */
#include <stdio.h>
#include <string.h>

#include "photo_match.h"

static int s_fail, s_checks;

#define CHECK(x)                                                                          \
    do {                                                                                  \
        s_checks++;                                                                       \
        if (!(x)) {                                                                       \
            s_fail++;                                                                     \
            printf("FAIL %s:%d: %s\n", __FILE__, __LINE__, #x);                            \
        }                                                                                 \
    } while (0)

/* The 7" weather library: every condition x daypart except the known gaps. */
static const char *GAPS[] = {
    "partly cloudy/night", "overcast/golden", "overcast/night", "rain/dawn",  "rain/golden", "rain/dusk",
    "rain/night",          "storm/dawn",      "storm/morning",  "storm/golden", "fog/golden", "fog/night",
    "wind/dust/dawn",      "wind/dust/morning", "wind/dust/golden", "wind/dust/dusk", "wind/dust/night",
};

static pm_tag_t lib[64];
static int lib_n;

static bool is_gap(int c, int d)
{
    char key[40];
    snprintf(key, sizeof(key), "%s/%s", pm_condition_name(c), pm_daypart_name(d));
    for (size_t i = 0; i < sizeof(GAPS) / sizeof(GAPS[0]); ++i) {
        if (strcmp(key, GAPS[i]) == 0) {
            return true;
        }
    }
    return false;
}

static void build_library(void)
{
    lib_n = 0;
    for (int c = 0; c < PM_COND_COUNT; ++c) {
        for (int d = 0; d < PM_DAYPART_COUNT; ++d) {
            if (is_gap(c, d)) {
                continue;
            }
            /* two photos per combination, to check the bucket holds all matches */
            for (int k = 0; k < 2; ++k) {
                lib[lib_n++] = (pm_tag_t){(int8_t)c, (int8_t)d};
            }
        }
    }
}

/* Expected fallback for each wanted combination against the library. */
static const struct {
    int cond, dp;
    int level;
    int got_cond, got_dp;
} EXPECT[] = {
    {PM_PARTLY, PM_NIGHT, PM_RELATED, PM_CLEAR, PM_NIGHT},
    {PM_OVERCAST, PM_GOLDEN, PM_NEAREST_DAYPART, PM_OVERCAST, PM_MIDDAY},
    {PM_OVERCAST, PM_NIGHT, PM_SAME_DAYPART, PM_COND_UNKNOWN, PM_NIGHT},
    {PM_RAIN, PM_DAWN, PM_NEAREST_DAYPART, PM_RAIN, PM_MORNING},
    {PM_RAIN, PM_GOLDEN, PM_NEAREST_DAYPART, PM_RAIN, PM_MIDDAY},
    {PM_RAIN, PM_DUSK, PM_NEAREST_DAYPART, PM_RAIN, PM_MIDDAY},
    {PM_RAIN, PM_NIGHT, PM_RELATED, PM_STORM, PM_NIGHT},
    {PM_STORM, PM_DAWN, PM_NEAREST_DAYPART, PM_STORM, PM_MIDDAY},
    {PM_STORM, PM_MORNING, PM_NEAREST_DAYPART, PM_STORM, PM_MIDDAY},
    {PM_STORM, PM_GOLDEN, PM_NEAREST_DAYPART, PM_STORM, PM_MIDDAY},
    {PM_FOG, PM_GOLDEN, PM_NEAREST_DAYPART, PM_FOG, PM_MIDDAY},
    {PM_FOG, PM_NIGHT, PM_SAME_DAYPART, PM_COND_UNKNOWN, PM_NIGHT},
    {PM_WIND, PM_DAWN, PM_NEAREST_DAYPART, PM_WIND, PM_MIDDAY},
    {PM_WIND, PM_MORNING, PM_NEAREST_DAYPART, PM_WIND, PM_MIDDAY},
    {PM_WIND, PM_GOLDEN, PM_NEAREST_DAYPART, PM_WIND, PM_MIDDAY},
    {PM_WIND, PM_DUSK, PM_NEAREST_DAYPART, PM_WIND, PM_MIDDAY},
    {PM_WIND, PM_NIGHT, PM_RELATED, PM_CLEAR, PM_NIGHT},
};

int main(void)
{
    int out[64], level;

    /* tag parsing */
    CHECK(pm_parse_condition("clear") == PM_CLEAR);
    CHECK(pm_parse_condition("partly_cloudy") == PM_PARTLY);
    CHECK(pm_parse_condition("Partly cloudy") == PM_PARTLY);
    CHECK(pm_parse_condition("overcast") == PM_OVERCAST);
    CHECK(pm_parse_condition("rain") == PM_RAIN);
    CHECK(pm_parse_condition("storm") == PM_STORM);
    CHECK(pm_parse_condition("fog") == PM_FOG);
    CHECK(pm_parse_condition("wind_dust") == PM_WIND);
    CHECK(pm_parse_condition("wind/dust") == PM_WIND);
    CHECK(pm_parse_condition("") == PM_COND_UNKNOWN);
    CHECK(pm_parse_condition(NULL) == PM_COND_UNKNOWN);
    CHECK(pm_parse_condition("beach") == PM_COND_UNKNOWN);
    for (int d = 0; d < PM_DAYPART_COUNT; ++d) {
        CHECK(pm_parse_daypart(pm_daypart_name(d)) == d);
    }
    CHECK(pm_parse_daypart("Night") == PM_NIGHT);
    CHECK(pm_parse_daypart("") == -1);

    build_library();
    printf("library: %d photos\n", lib_n);

    /* every combination: exact when present, otherwise the documented fallback */
    for (int c = 0; c < PM_COND_COUNT; ++c) {
        for (int d = 0; d < PM_DAYPART_COUNT; ++d) {
            int k = photo_match_bucket(lib, lib_n, c, d, out, 64, &level);
            CHECK(k > 0);
            int exp_level = PM_EXACT, exp_c = c, exp_d = d;
            for (size_t i = 0; i < sizeof(EXPECT) / sizeof(EXPECT[0]); ++i) {
                if (EXPECT[i].cond == c && EXPECT[i].dp == d) {
                    exp_level = EXPECT[i].level;
                    exp_c = EXPECT[i].got_cond;
                    exp_d = EXPECT[i].got_dp;
                }
            }
            if (is_gap(c, d) != (exp_level != PM_EXACT)) {
                printf("gap table mismatch for %s/%s\n", pm_condition_name(c), pm_daypart_name(d));
                CHECK(0);
            }
            bool ok = level == exp_level;
            for (int i = 0; i < k; ++i) {
                pm_tag_t t = lib[out[i]];
                if (exp_c != PM_COND_UNKNOWN && t.cond != exp_c) {
                    ok = false;
                }
                if (t.daypart != exp_d) {
                    ok = false;
                }
                /* never the wrong light */
                if ((t.daypart == PM_NIGHT) != (d == PM_NIGHT)) {
                    ok = false;
                }
            }
            if (exp_level == PM_EXACT && k != 2) {
                ok = false;
            }
            printf("want %-13s %-7s -> %-17s %s/%s (%d photo%s)%s\n", pm_condition_name(c), pm_daypart_name(d),
                   pm_level_name(level), pm_condition_name(lib[out[0]].cond), pm_daypart_name(lib[out[0]].daypart), k,
                   k == 1 ? "" : "s", ok ? "" : "   <-- UNEXPECTED");
            CHECK(ok);
        }
    }

    /* related condition: storm with no storm photos at any day daypart */
    {
        pm_tag_t t[] = {{PM_STORM, PM_NIGHT}, {PM_RAIN, PM_DUSK}, {PM_OVERCAST, PM_DUSK}, {PM_CLEAR, PM_MIDDAY}};
        int k = photo_match_bucket(t, 4, PM_STORM, PM_DUSK, out, 64, &level);
        CHECK(k == 1 && out[0] == 1 && level == PM_RELATED);
        /* rain missing at dusk too: overcast */
        t[1].daypart = PM_MIDDAY;
        k = photo_match_bucket(t, 4, PM_STORM, PM_DUSK, out, 64, &level);
        CHECK(k == 1 && out[0] == 2 && level == PM_RELATED);
        /* fog -> overcast */
        pm_tag_t f[] = {{PM_FOG, PM_NIGHT}, {PM_OVERCAST, PM_GOLDEN}, {PM_CLEAR, PM_GOLDEN}};
        k = photo_match_bucket(f, 3, PM_FOG, PM_GOLDEN, out, 64, &level);
        CHECK(k == 1 && out[0] == 1 && level == PM_RELATED);
        /* wind/dust -> partly cloudy */
        pm_tag_t w[] = {{PM_WIND, PM_NIGHT}, {PM_PARTLY, PM_DUSK}, {PM_CLEAR, PM_DUSK}};
        k = photo_match_bucket(w, 3, PM_WIND, PM_DUSK, out, 64, &level);
        CHECK(k == 1 && out[0] == 1 && level == PM_RELATED);
        /* partly cloudy -> clear */
        pm_tag_t p[] = {{PM_PARTLY, PM_NIGHT}, {PM_CLEAR, PM_DAWN}, {PM_OVERCAST, PM_DAWN}};
        k = photo_match_bucket(p, 3, PM_PARTLY, PM_DAWN, out, 64, &level);
        CHECK(k == 1 && out[0] == 1 && level == PM_RELATED);
    }

    /* same light before the other light */
    {
        pm_tag_t t[] = {{PM_CLEAR, PM_NIGHT}, {PM_RAIN, PM_MORNING}};
        int k = photo_match_bucket(t, 2, PM_STORM, PM_MIDDAY, out, 64, &level);
        CHECK(k == 1 && out[0] == 1 && level == PM_SAME_LIGHT);
        /* only night photos: a day request may use them */
        pm_tag_t n[] = {{PM_CLEAR, PM_NIGHT}, {PM_STORM, PM_NIGHT}};
        k = photo_match_bucket(n, 2, PM_CLEAR, PM_MIDDAY, out, 64, &level);
        CHECK(k == 2 && level == PM_ANY_TAGGED);
        /* night request, storm at night exists: exact, not a day photo */
        k = photo_match_bucket(n, 2, PM_STORM, PM_NIGHT, out, 64, &level);
        CHECK(k == 1 && out[0] == 1 && level == PM_EXACT);
    }

    /* untagged frame: old cycling over everything */
    {
        pm_tag_t t[] = {{PM_COND_UNKNOWN, -1}, {PM_COND_UNKNOWN, -1}, {PM_COND_UNKNOWN, -1}};
        int k = photo_match_bucket(t, 3, PM_STORM, PM_DUSK, out, 64, &level);
        CHECK(k == 3 && level == PM_CYCLING);
    }
    /* mixed: untagged photos are not used while tagged ones exist */
    {
        pm_tag_t t[] = {{PM_COND_UNKNOWN, -1}, {PM_CLEAR, PM_MIDDAY}};
        int k = photo_match_bucket(t, 2, PM_RAIN, PM_MIDDAY, out, 64, &level);
        CHECK(k == 1 && out[0] == 1 && level == PM_SAME_DAYPART);
    }
    /* empty list and small output buffer */
    CHECK(photo_match_bucket(lib, 0, PM_CLEAR, PM_MIDDAY, out, 64, &level) == 0);
    CHECK(photo_match_bucket(lib, lib_n, PM_CLEAR, PM_MIDDAY, out, 1, &level) == 1);

    printf("%d checks, %d failures\n", s_checks, s_fail);
    return s_fail ? 1 : 0;
}
