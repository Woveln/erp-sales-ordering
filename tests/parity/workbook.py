import io
import json
import posixpath
import re
import sys
import zipfile
from decimal import Decimal
from xml.etree import ElementTree as xml


def tag(node):
    return node.tag.split('}')[-1]


def tree(node):
    return [tag(node), node.attrib, node.text if (node.text or '').strip() else '',
            [tree(child) for child in node]]


def text(node):
    return ''.join(part.text or '' for part in node.iter() if tag(part) == 't')


def letters(column):
    result = ''
    while column:
        column, digit = divmod(column - 1, 26)
        result = chr(65 + digit) + result
    return result


def value(cell, strings):
    kind = cell.get('t', 'n')
    raw = cell.findtext('{*}v')
    if kind == 'inlineStr':
        return ['s', text(cell)]
    if raw is None:
        return ['blank', None]
    if kind == 's':
        if not raw.isdecimal():
            raise ValueError('shared string index')
        raw = strings[int(raw)]
    elif kind == 'n':
        number = Decimal(raw)
        if not number.is_finite() or abs(number.adjusted()) > 308:
            raise ValueError('non-finite number')
        raw = format(number, 'f')
        if '.' in raw:
            raw = raw.rstrip('0').rstrip('.')
    elif kind not in ('b', 'e', 'str', 'd'):
        raise ValueError(kind)
    return [kind, raw]


def sheet_data(sheet, strings):
    cells = {}
    row_attrs = {}
    previous = 0
    for row in sheet.findall('{*}sheetData/{*}row'):
        index = int(row.get('r', previous + 1))
        if not previous < index <= 1048576:
            raise ValueError('invalid row')
        previous = index
        row_attrs[index] = {key: val for key, val in row.items() if key not in ('r', 'spans')}
        column = 0
        for cell in row.findall('{*}c'):
            coordinate = cell.get('r', letters(column + 1) + str(index))
            match = re.fullmatch('([A-Z]{1,3})([1-9][0-9]*)', coordinate)
            if not match or int(match[2]) != index or coordinate in cells:
                raise ValueError(coordinate)
            column = 0
            for letter in match[1]:
                column = 26 * column + ord(letter) - 64
            if column > 16384:
                raise ValueError(coordinate)
            cells[coordinate] = value(cell, strings) + [cell.get('s', '0'),
                [tree(child) for child in cell if tag(child) == 'f']]
    return {'cells': cells, 'rows': row_attrs, 'layout': [tree(child) for child in sheet
            if tag(child) not in ('sheetData', 'dimension', 'pageMargins')]}


def fill(archive, path, sheet, values):
    ns = sheet.tag.split('}')[0] + '}'
    row = xml.SubElement(sheet.find('{*}sheetData'), ns + 'row', r='2')
    for index, val in enumerate(values, 1):
        if val:
            cell = xml.SubElement(row, ns + 'c', r=letters(index) + '2', t='inlineStr')
            xml.SubElement(xml.SubElement(cell, ns + 'is'), ns + 't').text = val
    stream = io.BytesIO()
    with zipfile.ZipFile(stream, 'w', zipfile.ZIP_DEFLATED) as output:
        for name in archive.namelist():
            output.writestr(name, xml.tostring(sheet, encoding='utf-8') if name == path else archive.read(name))
    sys.stdout.buffer.write(stream.getvalue())


def read(archive):
    if len(set(archive.namelist())) != len(archive.namelist()) or sum(item.file_size for item in archive.infolist()) > 33554432:
        raise ValueError('invalid workbook')
    relations = {}
    for rel in xml.fromstring(archive.read('xl/_rels/workbook.xml.rels')):
        target = posixpath.normpath(posixpath.join('/xl', rel.get('Target'))).lstrip('/')
        if rel.get('Id') in relations or not target.startswith('xl/') or rel.get('TargetMode'):
            raise ValueError(target)
        relations[rel.get('Id')] = (rel.get('Type').split('/')[-1], target)
    strings = []
    result = {'sheets': []}
    for kind, path in relations.values():
        if kind == 'sharedStrings':
            strings = [text(item) for item in xml.fromstring(archive.read(path))]
        if kind == 'styles':
            result['styles'] = tree(xml.fromstring(archive.read(path)))
    workbook = xml.fromstring(archive.read('xl/workbook.xml'))
    result['settings'] = [tree(node) for node in workbook if tag(node) in ('workbookPr', 'definedNames')]
    for entry in workbook.findall('{*}sheets/{*}sheet'):
        name = entry.get('name')
        identity = next(val for key, val in entry.items() if key.endswith('}id'))
        kind, path = relations[identity]
        if kind != 'worksheet' or not name or any(item['name'] == name for item in result['sheets']):
            raise ValueError(name)
        sheet = xml.fromstring(archive.read(path))
        if len(sys.argv) > 1 and name == '导入表':
            return fill(archive, path, sheet, json.loads(sys.argv[1]))
        result['sheets'].append(dict(name=name, state=entry.get('state', 'visible'), **sheet_data(sheet, strings)))
    if len(sys.argv) > 1 or not result['sheets']:
        raise ValueError('missing sheet')
    print(json.dumps(result))


if __name__ == '__main__':
    with zipfile.ZipFile(io.BytesIO(sys.stdin.buffer.read())) as source:
        read(source)
