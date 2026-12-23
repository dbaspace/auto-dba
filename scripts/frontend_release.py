"""Publish a KeePlus dist directory without deleting older hashed assets."""
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import tempfile
from urllib.request import Request, urlopen


def require(condition, message):
    if not condition:
        raise SystemExit(message)


def digest(data):
    return hashlib.sha256(data).hexdigest()


def inventory(source):
    files = {}
    for path in sorted(source.rglob('*')):
        relative = path.relative_to(source)
        if any(part == '.DS_Store' or part.startswith('._') for part in relative.parts):
            continue
        if path.is_file():
            name = relative.as_posix()
            files[name] = digest(path.read_bytes())
    require('index.html' in files and any(k.startswith('assets/index-') and k.endswith('.js')
                                          for k in files), '缺少首页或入口脚本')
    return files


def install(path, data):
    path.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as f:
        f.write(data)
    try:
        os.chmod(f.name, 0o644)
        os.replace(f.name, path)
    finally:
        if os.path.exists(f.name):
            os.unlink(f.name)


def verify(base, files):
    for name in [''] + list(files):
        url = base.rstrip('/') + '/' + name
        with urlopen(Request(url, headers={'Cache-Control': 'no-cache'}), timeout=10) as res:
            require(res.status == 200 and digest(res.read()) == files[name or 'index.html'],
                    '线上文件与发布包不一致 ' + url)
            cache = res.headers.get('Cache-Control', '').lower()
            mime = res.headers.get_content_type()
            if name in ('', 'index.html'):
                require(mime == 'text/html' and 'no-cache' in cache and 'must-revalidate' in cache,
                        '检查首页 Content-Type、Cache-Control 和网关配置 ' + url)
            elif name.endswith(('.js', '.css')):
                require(('javascript' in mime if name.endswith('.js') else mime == 'text/css')
                        and 'immutable' in cache, '检查静态资源类型和缓存策略 ' + url)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('action', choices=['manifest', 'stage', 'activate', 'verify'])
    parser.add_argument('source', type=Path, help='解压后的 dist 目录')
    parser.add_argument('destination', nargs='?', help='部署目录，verify 时填写站点 URL')
    args = parser.parse_args()
    source = args.source.resolve()
    manifest = source.parent / 'frontend-files.json'
    files = inventory(source)
    if args.action == 'manifest':
        # Vite 将懒加载依赖和静态导入写入 JS；缺包不能进入发布流程。
        for name in files:
            if name == 'index.html' or name.endswith('.js'):
                text = (source / name).read_text(encoding='utf-8')
                for match in re.finditer(r"""["'](?:/?assets/|\./)([\w.-]+-[\w-]{8}\.(?:js|css))["']""", text):
                    require('assets/' + match[1] in files, '缺少依赖 ' + match[1])
        manifest.write_text(json.dumps(files, indent=2), encoding='utf-8')
        return
    require(files == json.loads(manifest.read_text(encoding='utf-8')), '发布包文件与清单不一致')
    require(args.destination, '缺少部署目录或站点 URL')
    if args.action == 'verify':
        verify(args.destination, files)
    else:
        dest = Path(args.destination).resolve()
        require(dest != source, '部署目录与发布包目录必须分开')
        for name, expected in files.items():
            if name == 'index.html':
                continue
            target = dest / name
            if args.action == 'stage' and not (name.startswith('assets/') and target.exists()):
                install(target, (source / name).read_bytes())
            require(target.is_file() and digest(target.read_bytes()) == expected,
                    '目标文件缺失或内容冲突 ' + str(target))
        if args.action == 'activate':
            install(dest / 'index.html', (source / 'index.html').read_bytes())
    print(args.action, 'OK', len(files))


if __name__ == '__main__':
    main()
