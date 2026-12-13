# Copyright 2026 Matthew Rogers
# SPDX-License-Identifier: Apache-2.0

"""Test the SQLite example in the data dictionary using an in-memory database."""
import re
import sqlite3
import struct
import unittest
from pathlib import Path

DATA_DICTIONARY = Path(__file__).resolve().parents[1] / "docs" / "DATADICTIONARY.md"


class FieldVectors(unittest.TestCase):
    def setUp(self):
        draft = DATA_DICTIONARY.read_text(encoding='utf-8')
        self.db = sqlite3.connect(':memory:')
        self.addCleanup(self.db.close)
        self.db.executescript(re.search(r'^```sql\n(.*?)^```$', draft, re.M | re.S)[1])
        self.db.executescript("""
          INSERT INTO roots(root_id, absolute_path, label) VALUES ('r','/synthetic','Synthetic');
          INSERT INTO files(file_rowid,file_id,root_id,file_revision,relative_path,absolute_path,
              filename,file_family,size_bytes,stat_signature,first_seen_at,modified_at,last_seen_at)
              VALUES (1,'a','r',1,'scan.pdf','/synthetic/scan.pdf','scan.pdf','pdf',5,'s',1,1,1);
          INSERT INTO model_profiles(profile_rowid,role,profile_id,profile_revision,adapter,endpoint,model_id,created_at)
              VALUES (1,'embeddings','e',1,'openai_embeddings','https://example.invalid','e',1),
                     (2,'summarizer','s',1,'openai_chat','https://example.invalid','s',1);
        """)
        for g, state in [(1, 'serving'), (2, 'building')]:
            self.db.execute('''INSERT INTO embedding_generations(generation_id,profile_rowid,space_fingerprint,
                dimensions,filename_recipe,summary_recipe,query_recipe,state,created_at)
                VALUES (?,1,?,2,'f1','s1','q1',?,1)''', (g,str(g),state))

    def add_summary(self):
        self.db.executescript("""
          INSERT INTO samples(file_rowid,file_revision,method,ranges_json,sample_truncated,source_bytes_read,
              extractor_version,sample_hash,sampled_at) VALUES (1,1,'text','[]',1,5,'e1','sample',1);
          INSERT INTO summaries(file_rowid,file_revision,profile_rowid,summary_prompt_version,summary_input_hash,
              content_summary,summary_updated_at) VALUES (1,1,2,'v1','source','Keeps rain out.',1);
        """)

    def store(self, field, generation=1, rev=1, dims=2, blob=None):
        assert field in ('filename','summary')
        if blob is None:
            blob = struct.pack('<ff',1.,0.)
        self.db.execute(f'''INSERT INTO {field}_vectors(file_rowid,file_revision,generation_id,dimensions,
            embedding_input_hash,{field}_vector_f32le,embedded_at) VALUES (1,?,?,?,'input',?,1)''',
            (rev,generation,dims,blob))

    def coverage(self):
        return tuple(self.db.execute(f'SELECT count(*) FROM {k}_vectors').fetchone()[0]
                     for k in ('filename','summary'))

    def test_filename_needs_neither_sample_nor_summary(self):
        self.store('filename')
        self.assertEqual(self.coverage(), (1,0))
        with self.assertRaises(sqlite3.IntegrityError):
            self.store('summary')
        self.add_summary()
        self.store('summary')
        self.assertEqual(self.coverage(), (1,1))

    def test_replacement_and_purge_preserve_the_other_field(self):
        self.add_summary()
        for g in (1,2):
            for k in ('filename','summary'):
                self.store(k,g)
        self.db.execute("UPDATE summaries SET content_summary='Changed term' WHERE file_rowid=1")
        self.assertEqual(self.coverage(), (2,0))
        self.store('summary')
        self.db.execute("UPDATE files SET filename='other.pdf',relative_path='other.pdf',absolute_path='/synthetic/other.pdf'")
        self.assertEqual(self.coverage(), (0,1))
        self.store('filename')
        self.db.execute('DELETE FROM samples')
        self.assertEqual(self.coverage(), (1,0))
        self.db.execute('DELETE FROM roots')
        self.assertEqual(self.coverage(), (0,0))
        self.assertEqual(self.db.execute('PRAGMA foreign_key_check').fetchall(), [])

    def test_shape_revision_and_generation_integrity(self):
        self.add_summary()
        for k in ('filename','summary'):
            for args in ({'dims':3,'blob':bytes(12)}, {'blob':bytes(4)}, {'rev':2}, {'generation':999}):
                with self.subTest(field=k,args=args), self.assertRaises(sqlite3.IntegrityError):
                    self.store(k,**args)
            self.store(k)
            with self.assertRaises(sqlite3.IntegrityError):
                self.store(k)
            self.store(k,2)
        self.db.execute('DELETE FROM embedding_generations WHERE generation_id=2')
        self.assertEqual(self.coverage(), (1,1))


if __name__ == '__main__':
    unittest.main()
