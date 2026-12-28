"""Private CPU embeddings for customer-api; never exposed to desktop clients."""
import hashlib
import hmac
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import threading

import numpy as np
import onnxruntime as ort
from tokenizers import Tokenizer

MODEL = 'bge-small-zh-v1.5-int8'
FILES = {
    'model.onnx': 'b9837c19ce154ff0726d398ee77abbc03a7faf0476c6f93016c84e531be7ebb5',
    'tokenizer.json': '48cea5d44424912a6fd1ea647bf4fe50b55ab8b1e5879c3275f80e339e8fae26',
}


class Embedder:
    def __init__(self, root):
        for name, expected in FILES.items():
            digest = hashlib.sha256()
            with (root / name).open('rb') as source:
                for chunk in iter(lambda: source.read(1 << 20), b''):
                    digest.update(chunk)
            if digest.hexdigest() != expected:
                raise ValueError('Embedding asset checksum mismatch: ' + name)
        self.tokenizer = Tokenizer.from_file(str(root / 'tokenizer.json'))
        self.tokenizer.no_padding()
        self.tokenizer.no_truncation()
        options = ort.SessionOptions()
        options.intra_op_num_threads = 2
        options.inter_op_num_threads = 1
        options.execution_mode = ort.ExecutionMode.ORT_SEQUENTIAL
        self.session = ort.InferenceSession(str(root / 'model.onnx'), sess_options=options,
                                            providers=['CPUExecutionProvider'])
        self.inputs = {item.name for item in self.session.get_inputs()}
        self.lock = threading.Lock()

    def embed(self, texts, purpose):
        if (not isinstance(texts, list) or not 1 <= len(texts) <= 64
                or purpose not in ('document', 'query')
                or any(not isinstance(text, str) or not text.strip() or len(text) > 8000 for text in texts)):
            raise ValueError('Invalid embedding input')
        values = []
        with self.lock:
            for text in texts:
                if purpose == 'query':
                    text = '为这个句子生成表示以用于检索相关文章：' + text
                tokens = self.tokenizer.encode(text).ids
                pieces = [tokens[:1] + tokens[1:-1][start:start + 510] + tokens[-1:]
                          for start in range(0, len(tokens) - 2, 510)]
                total = np.zeros(512, dtype=np.float64)
                for start in range(0, len(pieces), 8):
                    batch = pieces[start:start + 8]
                    width = max(map(len, batch))
                    ids = np.zeros((len(batch), width), dtype=np.int64)
                    mask = np.zeros_like(ids)
                    for row, piece in enumerate(batch):
                        ids[row, :len(piece)] = piece
                        mask[row, :len(piece)] = 1
                    feed = {'input_ids': ids, 'attention_mask': mask, 'token_type_ids': np.zeros_like(ids)}
                    output = self.session.run(None, {key: value for key, value in feed.items() if key in self.inputs})[0]
                    if output.ndim == 3:
                        output = output[:, 0, :]
                    if output.shape != (len(batch), 512) or not np.isfinite(output).all():
                        raise RuntimeError('Invalid embedding output')
                    for vector, piece in zip(output, batch):
                        total += vector * (len(piece) - 2)
                length = np.linalg.norm(total)
                if not np.isfinite(length) or length <= 0:
                    raise RuntimeError('Empty embedding output')
                values.append((total / length).tolist())
        return values


class Handler(BaseHTTPRequestHandler):
    def setup(self):
        super().setup()
        self.connection.settimeout(30)

    def log_message(self, *args):
        pass

    def respond(self, status, value):
        content = json.dumps(value, ensure_ascii=False, separators=(',', ':'), allow_nan=False).encode()
        self.send_response(status)
        self.send_header('Content-Type', 'application/json; charset=utf-8')
        self.send_header('Cache-Control', 'no-store')
        self.send_header('Content-Length', str(len(content)))
        self.end_headers()
        self.wfile.write(content)

    def do_GET(self):
        if self.path != '/health':
            self.respond(404, {'error': 'Not found'})
            return
        self.respond(200, {'ready': True, 'model': MODEL, 'dimension': 512, 'network_inference': False})

    def do_POST(self):
        if self.path != '/v1/embeddings':
            self.respond(404, {'error': 'Not found'})
            return
        if not hmac.compare_digest(self.headers.get('Authorization', ''), 'Bearer ' + self.server.token):
            self.respond(401, {'error': 'Unauthorized'})
            return
        try:
            length = int(self.headers.get('Content-Length', '0'))
            if not 0 < length <= 2_100_000:
                raise ValueError('Invalid request size')
            request = json.loads(self.rfile.read(length))
            if not isinstance(request, dict) or request.get('model') != MODEL:
                raise ValueError('Unsupported model')
            vectors = self.server.embedder.embed(request.get('input'), request.get('purpose', 'document'))
        except (ValueError, TypeError, KeyError):
            self.respond(400, {'error': 'Invalid embedding request'})
            return
        except Exception as error:
            print('Embedding request failed: ' + type(error).__name__, flush=True)
            self.respond(503, {'error': 'Embedding inference unavailable'})
            return
        self.respond(200, {'object': 'list', 'model': MODEL,
            'data': [{'object': 'embedding', 'index': index, 'embedding': value}
                     for index, value in enumerate(vectors)]})


def main():
    token = os.environ['WORKBENCH_KNOWLEDGE_EMBEDDING_TOKEN']
    if len(token) < 32:
        raise ValueError('Internal embedding token is missing')
    root = Path(os.environ.get('WORKBENCH_KNOWLEDGE_MODEL_DIR', '/var/lib/customer-api/embedding/' + MODEL))
    embedder = Embedder(root)
    server = ThreadingHTTPServer(('127.0.0.1', int(os.environ.get('WORKBENCH_KNOWLEDGE_EMBEDDING_PORT', '8769'))), Handler)
    server.daemon_threads = True
    server.token = token
    server.embedder = embedder
    print('Private embedding service ready: ' + MODEL, flush=True)
    server.serve_forever()


if __name__ == '__main__':
    main()
