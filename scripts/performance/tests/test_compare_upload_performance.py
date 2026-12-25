"""Protect the independent performance gate from fast-but-corrupt and slow results."""
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest

SCRIPT = Path(__file__).resolve().parents[1]/'compare-upload-performance.py'

class PerformanceComparisonTest(unittest.TestCase):
    def run_case(self, duration, corrupt=False, mismatch=False, native=None):
        with tempfile.TemporaryDirectory() as directory:
            root=Path(directory)
            api={'pass':True,'state':'Committed','bytes':256,'sha256':'a'*64,'total_seconds':10}
            webdav={'passed':True,'source_unchanged':True,'size':256,'sha256':('b' if mismatch else 'a')*64,
                    'cases':[{'mode':mode,'passed':True,'committed':True,'cloud_matches':not corrupt,'total_seconds':duration} for mode in ['length','chunked']]}
            if native is not None:
                del api['sha256']
                api.update(verify_mode='fast',crc64='42',remote_crc64=native)
                for row in webdav['cases']:
                    row['crc64']='43' if mismatch else '42'
            (root/'api.json').write_text(json.dumps(api))
            (root/'webdav.json').write_text(json.dumps(webdav))
            result=subprocess.run([sys.executable,str(SCRIPT),str(root/'api.json'),str(root/'webdav.json'),str(root/'result.json')],capture_output=True,text=True)
            report=json.loads((root/'result.json').read_text()) if (root/'result.json').exists() else None
            return result.returncode,report

    def test_verified_but_slow_is_failure(self):
        code,report=self.run_case(20)
        self.assertEqual(code,1)
        self.assertFalse(report['passed'])

    def test_fast_corrupt_or_different_payload_is_not_evidence(self):
        for flags in [{'corrupt':True},{'mismatch':True}]:
            with self.subTest(flags=flags):
                code,report=self.run_case(1,**flags)
                self.assertEqual(code,2)
                self.assertIsNone(report)

    def test_native_receipts(self):
        self.assertEqual(self.run_case(10,native='42')[0],0)
        for flags in [dict(native=''),dict(native='43'),dict(native='42',mismatch=True),dict(native='42',corrupt=True)]:
            self.assertEqual(self.run_case(10,**flags)[0],2)

    def test_eighty_percent_boundary(self):
        code,report=self.run_case(12.5)
        self.assertEqual(code,0)
        self.assertTrue(report['passed'])

if __name__ == '__main__':
    unittest.main()
