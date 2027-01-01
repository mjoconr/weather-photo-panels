#!/usr/bin/env python3
"""Tests for indoor_receiver.py (standard library only): python3 -m unittest -v test_indoor_receiver"""
import json
import os
import tempfile
import threading
import unittest
import urllib.error
import urllib.request
from http.server import ThreadingHTTPServer

import indoor_receiver as ir


class ParseTest(unittest.TestCase):
    def test_full(self):
        rec = ir.parse_reading(b'{"sensor":"panel43","inTemp":21.5,"inHumidity":45,"pressure":1008.2}', now=100)
        self.assertEqual(rec, {"sensor": "panel43", "received": 100, "inTemp": 21.5,
                               "inHumidity": 45.0, "pressure": 1008.2})

    def test_temp_only(self):
        rec = ir.parse_reading(b'{"sensor":"panel","inTemp":19}', now=5)
        self.assertNotIn("inHumidity", rec)
        self.assertNotIn("pressure", rec)

    def test_rejects(self):
        for bad in [b"nope", b"[]", b'{"inHumidity":40}', b'{"inTemp":"x"}', b'{"inTemp":200}',
                    b'{"inTemp":20,"inHumidity":140}', b'{"inTemp":20,"sensor":"../x"}',
                    b'{"inTemp":true}']:
            with self.assertRaises(ir.ReadingError, msg=bad):
                ir.parse_reading(bad)


class HttpTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.httpd = ThreadingHTTPServer(("127.0.0.1", 0), ir.make_handler(self.tmp.name, "s3cret"))
        threading.Thread(target=self.httpd.serve_forever, daemon=True).start()
        self.url = "http://127.0.0.1:%d" % self.httpd.server_address[1]

    def tearDown(self):
        self.httpd.shutdown()
        self.httpd.server_close()
        self.tmp.cleanup()

    def post(self, body, token="s3cret", path="/indoor"):
        req = urllib.request.Request(self.url + path, data=body, method="POST")
        if token is not None:
            req.add_header("Authorization", "Bearer " + token)
        try:
            with urllib.request.urlopen(req) as r:
                return r.status
        except urllib.error.HTTPError as e:
            return e.code

    def test_store(self):
        self.assertEqual(self.post(b'{"sensor":"panel43","inTemp":21.5,"inHumidity":45.0,"pressure":1008.2}'), 200)
        with open(os.path.join(self.tmp.name, "panel43.json")) as f:
            rec = json.load(f)
        self.assertEqual(rec["inTemp"], 21.5)
        self.assertIn("received", rec)

    def test_auth_and_errors(self):
        self.assertEqual(self.post(b'{"inTemp":21}', token="wrong"), 401)
        self.assertEqual(self.post(b'{"inTemp":21}', token=None), 401)
        self.assertEqual(self.post(b'{"inTemp":999}'), 400)
        self.assertEqual(self.post(b'{"inTemp":21}', path="/other"), 404)
        self.assertEqual(self.post(b"x" * 2000), 413)


if __name__ == "__main__":
    unittest.main()
