#include "wifi_portal.h"

#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#include "cJSON.h"
#include "esp_http_server.h"
#include "esp_log.h"
#include "freertos/FreeRTOS.h"
#include "freertos/task.h"
#include "lwip/sockets.h"
#include "sdkconfig.h"
#include "galah_pair.h"
#include "wifi_setup.h"

#if CONFIG_WEATHER_WIFI_SETUP

static const char *TAG = "wifi_portal";

static httpd_handle_t s_httpd;
static TaskHandle_t s_dns_task;
static volatile bool s_dns_run;
static uint32_t s_ap_ip; /* network byte order */
static bool s_warned;

static const char PAGE[] =
    "<!doctype html><html lang=\"en\"><head><meta charset=\"utf-8\">\n"
    "<meta name=\"viewport\" content=\"width=device-width,initial-scale=1\">\n"
    "<title>Weather panel Wi-Fi</title>\n"
    "<style>\n"
    "body{font-family:-apple-system,system-ui,Segoe UI,Roboto,sans-serif;margin:0;background:#0c1014;color:#f4f7fb}\n"
    "main{max-width:28rem;margin:0 auto;padding:1rem 1rem 3rem}\n"
    "h1{font-size:1.35rem;margin:.3rem 0 .2rem}\n"
    "p{color:#8e9bab;margin:.2rem 0 1rem}\n"
    ".net{display:flex;justify-content:space-between;align-items:center;width:100%;padding:.75rem .9rem;margin:.35rem 0;border:1px solid #2c3846;border-radius:.6rem;background:#171e27;color:inherit;font-size:1rem;text-align:left}\n"
    ".net.sel{border-color:#4c8dff;background:#1a2638}\n"
    ".sig{color:#8e9bab;font-size:.85rem;white-space:nowrap;margin-left:.6rem}\n"
    ".link{background:none;border:0;color:#79b6ff;font-size:.95rem;padding:.4rem 0}\n"
    "label{display:block;margin:1rem 0 .3rem;color:#8e9bab}\n"
    "input[type=text],input[type=password]{box-sizing:border-box;width:100%;padding:.8rem;font-size:1rem;border-radius:.6rem;border:1px solid #2c3846;background:#10161c;color:inherit}\n"
    ".row{display:flex;align-items:center;gap:.5rem;margin-top:.6rem;color:#8e9bab}\n"
    ".go{width:100%;margin-top:1.2rem;padding:.9rem;font-size:1.1rem;border:0;border-radius:.6rem;background:#4c8dff;color:#fff}\n"
    ".go:disabled{opacity:.5}\n"
    "#msg{margin-top:1rem;padding:.9rem;border-radius:.6rem;background:#171e27;display:none;line-height:1.4}\n"
    ".ok{color:#7ddc8a}.bad{color:#ff9a6c}\n"
    "</style></head><body><main>\n"
    "<h1>Weather panel Wi-Fi</h1>\n"
    "<p>Pick your home network and enter its password.</p>\n"
    "<div id=\"list\"><p>Looking for networks&hellip;</p></div>\n"
    "<button class=\"link\" id=\"rescan\" type=\"button\">Scan again</button>\n"
    "<form id=\"f\" autocomplete=\"off\">\n"
    "<label for=\"ssid\">Network name</label>\n"
    "<input type=\"text\" id=\"ssid\" maxlength=\"32\" autocapitalize=\"none\" autocorrect=\"off\" spellcheck=\"false\" required>\n"
    "<label for=\"pass\">Password</label>\n"
    "<input type=\"password\" id=\"pass\" maxlength=\"64\" autocapitalize=\"none\" autocorrect=\"off\" spellcheck=\"false\">\n"
    "<div class=\"row\"><input type=\"checkbox\" id=\"show\"><span>Show password</span></div>\n"
    "<button class=\"go\" id=\"save\" type=\"submit\">Save and connect</button>\n"
    "</form>\n"
    "<div id=\"msg\"></div>\n"
    "<div id=\"pair\" style=\"display:none;margin-top:2rem\">\n"
    "<h1>galah photos</h1>\n"
    "<p id=\"pairtxt\"></p>\n"
    "<button class=\"go\" id=\"pairgo\" type=\"button\">Pair with galah</button>\n"
    "</div>\n"
    "</main><script>\n"
    "var $=function(i){return document.getElementById(i)},polling=null,misses=0,ap='';\n"
    "function esc(s){var d=document.createElement('div');d.textContent=s;return d.innerHTML}\n"
    "function bars(r){return r>-55?'\\u2582\\u2584\\u2586\\u2588':r>-67?'\\u2582\\u2584\\u2586':r>-78?'\\u2582\\u2584':'\\u2582'}\n"
    "function show(t,c){var m=$('msg');m.style.display='block';m.className=c||'';m.innerHTML=t}\n"
    "function pick(b,s,lock){var a=document.querySelectorAll('.net');for(var i=0;i<a.length;i++)a[i].classList.remove('sel');b.classList.add('sel');$('ssid').value=s;if(lock){$('pass').focus()}else{$('pass').value=''}}\n"
    "function scan(){fetch('/scan').then(function(r){return r.json()}).then(function(j){ap=j.ap||'';var l=$('list');l.innerHTML='';\n"
    "if(!j.aps.length){l.innerHTML='<p>'+(j.busy?'Still looking&hellip;':'No networks found. Type the name below.')+'</p>';if(j.busy)setTimeout(scan,3000);return}\n"
    "j.aps.forEach(function(a){var b=document.createElement('button');b.type='button';b.className='net';\n"
    "b.innerHTML='<span>'+esc(a.s)+'</span><span class=\"sig\">'+(a.l?'\\ud83d\\udd12 ':'')+bars(a.r)+'</span>';\n"
    "b.onclick=function(){pick(b,a.s,a.l)};l.appendChild(b)})}).catch(function(){setTimeout(scan,3000)})}\n"
    "$('rescan').onclick=function(){$('list').innerHTML='<p>Looking for networks&hellip;</p>';scan()};\n"
    "$('show').onchange=function(){$('pass').type=this.checked?'text':'password'};\n"
    "function poll(){fetch('/status',{cache:'no-store'}).then(function(r){return r.json()}).then(function(j){misses=0;\n"
    "if(j.phase==='testing'){show('Trying <b>'+esc(j.target)+'</b>&hellip; this takes up to 30 seconds.');return}\n"
    "clearInterval(polling);polling=null;$('save').disabled=false;\n"
    "if(j.phase==='ok'){show('&#10003; '+esc(j.message)+'. Saved. The panel closes this hotspot in a few seconds; you can rejoin your normal Wi-Fi.','ok')}\n"
    "else{show(esc(j.message)+'. Check the name and password and try again.','bad')}}).catch(function(){\n"
    "if(++misses>=4){clearInterval(polling);polling=null;$('save').disabled=false;\n"
    "show('Your phone lost the panel\\'s hotspot. That is normal when the panel joins your network. Look at the panel: it says <b>Connected</b> if it worked. If not, rejoin <b>'+esc(ap)+'</b> and try again.')}})}\n"
    "$('f').onsubmit=function(e){e.preventDefault();var s=$('ssid').value.trim(),p=$('pass').value;\n"
    "if(!s){show('Enter the network name.','bad');return}\n"
    "if(p.length>0&&p.length<8){show('Wi-Fi passwords are at least 8 characters.','bad');return}\n"
    "$('save').disabled=true;show('Sending&hellip;');\n"
    "fetch('/save',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({ssid:s,pass:p})}).then(function(r){\n"
    "if(!r.ok)throw r;misses=0;polling=setInterval(poll,1000);poll()}).catch(function(){$('save').disabled=false;show('The panel is busy. Wait a moment and try again.','bad')})};\n"
    "fetch('/status',{cache:'no-store'}).then(function(r){return r.json()}).then(function(j){if(!j.galah)return;$('pair').style.display='block';\n"
    "$('pairtxt').textContent=j.paired?'This panel has its own galah token. Pair again to replace it.':'Give this panel its own galah token instead of the shared frame token.';\n"
    "$('pairgo').textContent=j.paired?'Re-pair panel':'Pair with galah'}).catch(function(){});\n"
    "$('pairgo').onclick=function(){$('pairgo').disabled=true;fetch('/pair',{method:'POST'}).then(function(r){if(!r.ok)throw r;\n"
    "show('The panel closes this hotspot and shows a QR code. Rejoin your home Wi-Fi, then scan the code with your phone to approve the panel in galah.','ok')}).catch(function(){\n"
    "$('pairgo').disabled=false;show('The panel is not on your home Wi-Fi yet. Connect it first, then pair.','bad')})};\n"
    "scan();\n"
    "</script></body></html>\n";

/* Serve only clients on the setup hotspot. While setup is open on a panel
 * that is also on the home network, the same server is reachable from the
 * LAN; nobody there should be able to change the panel's Wi-Fi. */
static bool from_hotspot(httpd_req_t *req)
{
    int fd = httpd_req_to_sockfd(req);
    struct sockaddr_storage addr;
    socklen_t len = sizeof(addr);
    if (getsockname(fd, (struct sockaddr *)&addr, &len) != 0) {
        return false;
    }
    uint32_t local = 0;
    if (addr.ss_family == AF_INET) {
        local = ((struct sockaddr_in *)&addr)->sin_addr.s_addr;
    }
#if CONFIG_LWIP_IPV6
    else if (addr.ss_family == AF_INET6) {
        /* IPv4 clients on a dual-stack socket appear as ::ffff:a.b.c.d */
        const uint8_t *raw = (const uint8_t *)&((struct sockaddr_in6 *)&addr)->sin6_addr;
        memcpy(&local, raw + 12, sizeof(local));
    }
#endif
    if (local == s_ap_ip) {
        return true;
    }
    if (!s_warned) {
        s_warned = true;
        ESP_LOGW(TAG, "refusing portal request that did not arrive on the setup hotspot");
    }
    return false;
}

static esp_err_t refuse(httpd_req_t *req)
{
    httpd_resp_send_err(req, HTTPD_404_NOT_FOUND, NULL);
    return ESP_OK;
}

static void no_cache(httpd_req_t *req)
{
    httpd_resp_set_hdr(req, "Cache-Control", "no-store");
}

static esp_err_t page_get(httpd_req_t *req)
{
    if (!from_hotspot(req)) {
        return refuse(req);
    }
    no_cache(req);
    httpd_resp_set_type(req, "text/html; charset=utf-8");
    return httpd_resp_send(req, PAGE, sizeof(PAGE) - 1);
}

/* Every other URL, including the phones' connectivity probes
 * (/hotspot-detect.html, /generate_204, /gen_204, /ncsi.txt,
 * /connecttest.txt, /canonical.html, /success.txt), gets a redirect to the
 * page. A probe that does not see its expected answer makes the phone open
 * the sign-in sheet on its own. */
static esp_err_t redirect_get(httpd_req_t *req)
{
    if (!from_hotspot(req)) {
        return refuse(req);
    }
    no_cache(req);
    httpd_resp_set_status(req, "302 Found");
    httpd_resp_set_hdr(req, "Location", "http://192.168.4.1/");
    httpd_resp_set_type(req, "text/html");
    return httpd_resp_sendstr(req, "<a href=\"http://192.168.4.1/\">Weather panel Wi-Fi setup</a>");
}

static esp_err_t send_json(httpd_req_t *req, cJSON *root)
{
    char *text = cJSON_PrintUnformatted(root);
    cJSON_Delete(root);
    if (text == NULL) {
        return httpd_resp_send_500(req);
    }
    no_cache(req);
    httpd_resp_set_type(req, "application/json");
    esp_err_t err = httpd_resp_sendstr(req, text);
    cJSON_free(text);
    return err;
}

static esp_err_t scan_get(httpd_req_t *req)
{
    if (!from_hotspot(req)) {
        return refuse(req);
    }
    enum { MAX_APS = 20 };
    wifi_ap_record_t *aps = calloc(MAX_APS, sizeof(wifi_ap_record_t));
    if (aps == NULL) {
        return httpd_resp_send_500(req);
    }
    bool busy = false;
    int n = wifi_setup_scan(aps, MAX_APS, &busy);
    wifi_setup_status_t st;
    wifi_setup_status(&st);

    cJSON *root = cJSON_CreateObject();
    cJSON_AddBoolToObject(root, "busy", busy);
    cJSON_AddStringToObject(root, "ap", st.ap_ssid);
    cJSON *list = cJSON_AddArrayToObject(root, "aps");
    for (int i = 0; i < n; i++) {
        cJSON *item = cJSON_CreateObject();
        char ssid[33];
        snprintf(ssid, sizeof(ssid), "%s", (const char *)aps[i].ssid);
        cJSON_AddStringToObject(item, "s", ssid);
        cJSON_AddNumberToObject(item, "r", aps[i].rssi);
        cJSON_AddNumberToObject(item, "l", aps[i].authmode == WIFI_AUTH_OPEN ? 0 : 1);
        cJSON_AddItemToArray(list, item);
    }
    free(aps);
    return send_json(req, root);
}

static const char *phase_name(wifi_setup_phase_t phase)
{
    switch (phase) {
    case WIFI_SETUP_PHASE_TESTING:
        return "testing";
    case WIFI_SETUP_PHASE_OK:
        return "ok";
    case WIFI_SETUP_PHASE_FAILED:
        return "failed";
    default:
        return "waiting";
    }
}

static char s_target[33];

static esp_err_t status_get(httpd_req_t *req)
{
    if (!from_hotspot(req)) {
        return refuse(req);
    }
    wifi_setup_status_t st;
    wifi_setup_status(&st);
    cJSON *root = cJSON_CreateObject();
    cJSON_AddStringToObject(root, "phase", phase_name(st.phase));
    cJSON_AddStringToObject(root, "message", st.message);
    cJSON_AddStringToObject(root, "target", s_target);
    cJSON_AddBoolToObject(root, "connected", st.sta_connected);
    cJSON_AddBoolToObject(root, "galah", galah_configured());
    cJSON_AddBoolToObject(root, "paired", galah_token_kind() == GALAH_TOKEN_PANEL);
    return send_json(req, root);
}

/* "Pair with galah": close the hotspot and show the pairing QR code. Needs the
 * home network (the phone approves the panel on galah's admin page). */
static esp_err_t pair_post(httpd_req_t *req)
{
    if (!from_hotspot(req)) {
        return refuse(req);
    }
    wifi_setup_status_t st;
    wifi_setup_status(&st);
    bool ok = galah_configured() && st.sta_connected;
    memset(&st, 0, sizeof(st));
    if (!ok) {
        httpd_resp_send_err(req, HTTPD_400_BAD_REQUEST, "not on the home network");
        return ESP_OK;
    }
    galah_pair_request(true);
    httpd_resp_set_type(req, "application/json");
    return httpd_resp_sendstr(req, "{\"ok\":true}");
}

static esp_err_t save_post(httpd_req_t *req)
{
    if (!from_hotspot(req)) {
        return refuse(req);
    }
    char body[256];
    if (req->content_len <= 0 || req->content_len >= sizeof(body)) {
        httpd_resp_send_err(req, HTTPD_400_BAD_REQUEST, "bad length");
        return ESP_OK;
    }
    int got = 0;
    while (got < (int)req->content_len) {
        int n = httpd_req_recv(req, body + got, req->content_len - got);
        if (n == HTTPD_SOCK_ERR_TIMEOUT) {
            continue;
        }
        if (n <= 0) {
            return ESP_FAIL;
        }
        got += n;
    }
    body[got] = '\0';

    cJSON *root = cJSON_Parse(body);
    memset(body, 0, sizeof(body));
    const cJSON *ssid = root ? cJSON_GetObjectItemCaseSensitive(root, "ssid") : NULL;
    const cJSON *pass = root ? cJSON_GetObjectItemCaseSensitive(root, "pass") : NULL;
    bool ok = cJSON_IsString(ssid) && cJSON_IsString(pass) &&
              wifi_setup_submit(ssid->valuestring, pass->valuestring);
    if (ok) {
        snprintf(s_target, sizeof(s_target), "%s", ssid->valuestring);
    }
    if (cJSON_IsString(pass) && pass->valuestring) {
        memset(pass->valuestring, 0, strlen(pass->valuestring));
    }
    cJSON_Delete(root);
    if (!ok) {
        httpd_resp_send_err(req, HTTPD_400_BAD_REQUEST, "busy or invalid");
        return ESP_OK;
    }
    no_cache(req);
    httpd_resp_set_type(req, "application/json");
    return httpd_resp_sendstr(req, "{\"ok\":true}");
}

/* ---- DNS: every A query gets the hotspot address ---------------------- */

static void dns_task(void *arg)
{
    (void)arg;
    int sock = socket(AF_INET, SOCK_DGRAM, IPPROTO_UDP);
    if (sock < 0) {
        ESP_LOGE(TAG, "dns socket failed");
        s_dns_task = NULL;
        vTaskDelete(NULL);
        return;
    }
    struct sockaddr_in bind_addr = {
        .sin_family = AF_INET,
        .sin_port = htons(53),
        .sin_addr.s_addr = s_ap_ip, /* hotspot only, not the home network */
    };
    struct timeval tv = {.tv_sec = 1, .tv_usec = 0};
    setsockopt(sock, SOL_SOCKET, SO_RCVTIMEO, &tv, sizeof(tv));
    if (bind(sock, (struct sockaddr *)&bind_addr, sizeof(bind_addr)) != 0) {
        ESP_LOGE(TAG, "dns bind failed");
        close(sock);
        s_dns_task = NULL;
        vTaskDelete(NULL);
        return;
    }

    uint8_t buf[512];
    while (s_dns_run) {
        struct sockaddr_in from;
        socklen_t from_len = sizeof(from);
        int n = recvfrom(sock, buf, sizeof(buf) - 16, 0, (struct sockaddr *)&from, &from_len);
        if (n < 12) {
            continue;
        }
        /* Standard queries only (QR=0, opcode 0) with at least one question. */
        if ((buf[2] & 0xf8) != 0 || ((buf[4] << 8) | buf[5]) == 0) {
            continue;
        }
        int pos = 12;
        while (pos < n && buf[pos] != 0) {
            if ((buf[pos] & 0xc0) != 0) {
                pos = n; /* no compression in a question */
                break;
            }
            pos += buf[pos] + 1;
        }
        if (pos + 5 > n) {
            continue;
        }
        pos++; /* the root label */
        uint16_t qtype = (uint16_t)((buf[pos] << 8) | buf[pos + 1]);
        pos += 4;

        bool answer = qtype == 1 || qtype == 255; /* A or ANY */
        buf[2] = 0x80 | (buf[2] & 0x01); /* response, keep RD */
        buf[3] = 0x80;                   /* RA, no error */
        buf[4] = 0;
        buf[5] = 1;
        buf[6] = 0;
        buf[7] = answer ? 1 : 0;
        memset(buf + 8, 0, 4);
        int len = pos;
        if (answer) {
            const uint8_t *ip = (const uint8_t *)&s_ap_ip;
            const uint8_t rr[] = {0xc0, 0x0c, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0x00, 0x0a,
                                  0x00, 0x04, ip[0], ip[1], ip[2], ip[3]};
            memcpy(buf + len, rr, sizeof(rr));
            len += sizeof(rr);
        }
        sendto(sock, buf, len, 0, (struct sockaddr *)&from, from_len);
    }
    close(sock);
    s_dns_task = NULL;
    vTaskDelete(NULL);
}

esp_err_t wifi_portal_start(uint32_t ap_ip)
{
    if (s_httpd != NULL) {
        return ESP_OK;
    }
    s_ap_ip = ap_ip;
    s_warned = false;
    s_target[0] = '\0';

    httpd_config_t cfg = HTTPD_DEFAULT_CONFIG();
    cfg.uri_match_fn = httpd_uri_match_wildcard;
    cfg.max_open_sockets = 4;
    cfg.lru_purge_enable = true;
    cfg.stack_size = 6144;
    cfg.max_uri_handlers = 8;
    esp_err_t err = httpd_start(&s_httpd, &cfg);
    if (err != ESP_OK) {
        s_httpd = NULL;
        return err;
    }
    const httpd_uri_t uris[] = {
        {.uri = "/", .method = HTTP_GET, .handler = page_get},
        {.uri = "/scan", .method = HTTP_GET, .handler = scan_get},
        {.uri = "/status", .method = HTTP_GET, .handler = status_get},
        {.uri = "/save", .method = HTTP_POST, .handler = save_post},
        {.uri = "/pair", .method = HTTP_POST, .handler = pair_post},
        {.uri = "/*", .method = HTTP_GET, .handler = redirect_get},
    };
    for (size_t i = 0; i < sizeof(uris) / sizeof(uris[0]); i++) {
        httpd_register_uri_handler(s_httpd, &uris[i]);
    }

    s_dns_run = true;
    if (xTaskCreate(dns_task, "portal_dns", 3072, NULL, 4, &s_dns_task) != pdPASS) {
        s_dns_task = NULL;
        ESP_LOGE(TAG, "dns task create failed");
    }
    return ESP_OK;
}

void wifi_portal_stop(void)
{
    s_dns_run = false;
    for (int i = 0; i < 30 && s_dns_task != NULL; i++) {
        vTaskDelay(pdMS_TO_TICKS(100));
    }
    if (s_httpd != NULL) {
        httpd_stop(s_httpd);
        s_httpd = NULL;
    }
}

#else

esp_err_t wifi_portal_start(uint32_t ap_ip)
{
    (void)ap_ip;
    return ESP_ERR_NOT_SUPPORTED;
}

void wifi_portal_stop(void) {}

#endif
