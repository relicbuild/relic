-- name: GetItem :one
SELECT * FROM items WHERE repo_key = @repo_key AND path = @path AND name = @name;

-- name: ListItemsAt :many
-- The paths and names come as parallel JSON arrays, zipped by index.
WITH given_paths AS MATERIALIZED (SELECT key, value FROM json_each(@paths)),
     given_names AS MATERIALIZED (SELECT key, value FROM json_each(@names))
SELECT * FROM items
WHERE repo_key = @repo_key
  AND (path, name) IN (SELECT p.value, n.value FROM given_paths AS p JOIN given_names AS n ON n.key = p.key);

-- name: GetItemForUpdate :one
SELECT * FROM items WHERE repo_key = @repo_key AND path = @path AND name = @name;

-- name: InsertFile :one
INSERT INTO items (id, repo_key, path, name, type, size, sha1, sha256, md5,
                   created, created_by, modified, modified_by, updated)
VALUES (@id, @repo_key, @path, @name, 'file', @size, @sha1, @sha256, @md5,
        @now, @username, @now, @username, @now)
ON CONFLICT (repo_key, path, name) DO NOTHING
RETURNING id;

-- name: OverwriteFile :exec
UPDATE items
SET size = @size, sha1 = @sha1, sha256 = @sha256, md5 = @md5,
    modified = @now, modified_by = @username, updated = @now
WHERE id = @id;

-- name: RevalidateItem :execrows
UPDATE items SET updated = @now WHERE id = @id AND sha256 = @sha256;

-- name: SetItemCreated :exec
UPDATE items SET created = @created, created_by = @created_by WHERE id = @id;

-- name: InsertMovedFile :one
INSERT INTO items (id, repo_key, path, name, type, size, sha1, sha256, md5,
                   created, created_by, modified, modified_by, updated)
VALUES (@id, @repo_key, @path, @name, 'file', @size, @sha1, @sha256, @md5,
        @created, @created_by, @now, @username, @now)
ON CONFLICT (repo_key, path, name) DO NOTHING
RETURNING id;

-- name: CopyItemProperties :exec
INSERT INTO item_properties (item_id, key, value)
SELECT @to_id, p.key, p.value FROM item_properties p WHERE p.item_id = @from_id;

-- name: DeleteItemByID :execrows
DELETE FROM items WHERE id = @id;

-- name: EnsureFolders :many
WITH given_ids AS MATERIALIZED (SELECT key, value FROM json_each(@ids)),
     given_paths AS MATERIALIZED (SELECT key, value FROM json_each(@paths)),
     given_names AS MATERIALIZED (SELECT key, value FROM json_each(@names))
INSERT INTO items (id, repo_key, path, name, type, created, created_by, modified, modified_by, updated)
SELECT w.value, @repo_key, p.value, n.value, 'folder', @now, @username, @now, @username, @now
FROM given_ids AS w
JOIN given_paths AS p ON p.key = w.key
JOIN given_names AS n ON n.key = w.key
WHERE true
ON CONFLICT (repo_key, path, name) DO NOTHING;
WITH given_paths AS MATERIALIZED (SELECT key, value FROM json_each(@paths)),
     given_names AS MATERIALIZED (SELECT key, value FROM json_each(@names))
SELECT i.path, i.name FROM given_paths AS p
JOIN given_names AS n ON n.key = p.key
CROSS JOIN items i
WHERE i.repo_key = @repo_key AND i.path = p.value AND i.name = n.value AND i.type = 'file';

-- name: ListChildren :many
SELECT * FROM items WHERE repo_key = @repo_key AND path = @path ORDER BY name;

-- name: ListFilesUnder :many
-- prefix is the LIKE-escaped folder path + '/%'.
SELECT * FROM items
WHERE repo_key = @repo_key AND type = 'file'
  AND (path = @folder OR path LIKE @prefix ESCAPE '\' OR @folder = '.')
ORDER BY path, name;

-- name: DeleteSubtree :many
DELETE FROM items
WHERE ((repo_key = @repo_key AND path = @path AND name = @name)
    OR (repo_key = @repo_key AND path = @full_path)
    OR (repo_key = @repo_key AND path >= @full_path || '/' AND path < @full_path || '0'
        AND +path LIKE @prefix ESCAPE '\'))
RETURNING sha256;

-- name: RenameSubtree :exec
UPDATE items SET
  path = CASE WHEN path = @path AND name = @name THEN @new_path
              ELSE @new_full_path || substr(path, length(@full_path) + 1) END,
  name = CASE WHEN path = @path AND name = @name THEN @new_name ELSE name END
WHERE ((repo_key = @repo_key AND path = @path AND name = @name)
    OR (repo_key = @repo_key AND path = @full_path)
    OR (repo_key = @repo_key AND path >= @full_path || '/' AND path < @full_path || '0'
        AND +path LIKE @prefix ESCAPE '\'));

-- name: DeleteEmptyFolder :execrows
DELETE FROM items
WHERE items.repo_key = @repo_key AND items.path = @path AND items.name = @name AND items.type = 'folder'
  AND NOT EXISTS (SELECT 1 FROM items children WHERE children.repo_key = @repo_key AND children.path = @full_path);

-- name: DeleteRepositoryItems :many
DELETE FROM items WHERE repo_key = @repo_key RETURNING sha256;

-- name: GetItemProperties :many
SELECT key, value FROM item_properties WHERE item_id = @item_id ORDER BY key, value;

-- name: DeleteItemProperties :exec
DELETE FROM item_properties WHERE item_id = @item_id;

-- name: DeleteItemPropertyKeys :exec
DELETE FROM item_properties WHERE item_id = @item_id AND key IN (SELECT value FROM json_each(@keys));

-- name: AddItemProperties :exec
-- The keys and values come as parallel JSON arrays. WHERE true lets SQLite
-- parse the ON CONFLICT clause after a join.
WITH given_keys AS MATERIALIZED (SELECT key, value FROM json_each(@keys)),
     given_values AS MATERIALIZED (SELECT key, value FROM json_each(@vals))
INSERT INTO item_properties (item_id, key, value)
SELECT @item_id, k.value, v.value
FROM given_keys AS k
JOIN given_values AS v ON v.key = k.key
WHERE true
ON CONFLICT DO NOTHING;

-- name: ListSubtree :many
SELECT * FROM items
WHERE ((repo_key = @repo_key AND path = @path AND name = @name)
    OR (repo_key = @repo_key AND path = @full_path)
    OR (repo_key = @repo_key AND path >= @full_path || '/' AND path < @full_path || '0'
        AND +path LIKE @prefix ESCAPE '\'))
ORDER BY path, name;

-- name: SummarizeFilesNamed :one
-- The files of a repository whose name matches pattern (a LIKE pattern): how
-- many, their bytes and their latest change.
SELECT count(*) AS files, coalesce(sum(size), 0) AS bytes,
       coalesce(max(updated), '1970-01-01 00:00:00.000000+00:00') AS last_updated
FROM items
WHERE repo_key = @repo_key AND type = 'file' AND name LIKE @pattern ESCAPE '\';

-- name: ListRepositoryItems :many
SELECT * FROM items WHERE repo_key = @repo_key ORDER BY path, name;

-- name: ListSubtreePage :many
-- ListSubtree's items after (@after_path, @after_name), at most @max. Each
-- part reads one range of the index in order from the cursor, so a page
-- reads about @max rows; the unary + keeps the other terms from bounding it.
SELECT * FROM items
WHERE repo_key = @repo_key AND path = @path AND name = @name AND (+path, name) > (@after_path, @after_name)
UNION ALL
SELECT * FROM items
WHERE repo_key = @repo_key AND path = @full_path AND name >= iif(@after_path = @full_path, @after_name, '')
  AND (+path, name) > (@after_path, @after_name)
UNION ALL
SELECT * FROM items
WHERE repo_key = @repo_key
  AND (path, name) >= (max(@full_path || '/', @after_path), iif(@after_path >= @full_path || '/', @after_name, ''))
  AND path < @full_path || '0'
  AND +path LIKE @prefix ESCAPE '\' AND (+path, name) > (@after_path, @after_name)
ORDER BY path, name
LIMIT @max;

-- name: ListRepositoryItemsPage :many
-- ListRepositoryItems' items after (@after_path, @after_name), at most @max.
SELECT * FROM items
WHERE repo_key = @repo_key AND (path, name) > (@after_path, @after_name)
ORDER BY path, name
LIMIT @max;

-- name: FindFilesBySha256 :many
-- Files in a repository with the given content, below prefix (LIKE-escaped
-- folder path + '/%', or '%' for the whole repository).
SELECT * FROM items
WHERE repo_key = @repo_key AND sha256 = @sha256 AND type = 'file' AND path LIKE @prefix ESCAPE '\'
ORDER BY path, name
LIMIT 50;

-- name: FindFilesNamed :many
-- Files with one of the given names below prefix (as for FindFilesBySha256).
SELECT * FROM items
WHERE repo_key = @repo_key AND type = 'file' AND name IN (SELECT value FROM json_each(@names))
  AND path LIKE @prefix ESCAPE '\'
ORDER BY path, name;

-- name: FindFilesByProperty :many
SELECT i.* FROM items i
WHERE i.repo_key = @repo_key AND i.type = 'file' AND EXISTS (
    SELECT 1 FROM item_properties p WHERE p.item_id = i.id AND p.key = @key AND lower(p.value) = lower(@value)
)
ORDER BY i.path, i.name;

-- name: FindFilesByContent :many
SELECT i.* FROM items i JOIN blobs b ON b.sha256 = i.sha256
WHERE i.type = 'file'
  AND ((@sha256 <> '' AND i.sha256 = @sha256) OR (@sha1 <> '' AND b.sha1 = @sha1))
LIMIT 100;

-- name: SearchItemsByName :many
-- Items of one repository whose name contains a term (case-insensitive
-- beyond ASCII, as ILIKE is; the caller escapes LIKE wildcards). ESCAPE '\'
-- is PostgreSQL's default, which SQLite lacks.
SELECT * FROM items
WHERE repo_key = @repo_key AND unicode_lower(name) LIKE unicode_lower(@pattern) ESCAPE '\' AND name <> '.'
ORDER BY path, name
LIMIT @max_rows;

-- name: ListItemsWithProperty :many
SELECT i.*, p.value AS property_value FROM items i
JOIN item_properties p ON p.item_id = i.id
WHERE i.repo_key = @repo_key AND p.key = @key
ORDER BY p.value DESC, i.path, i.name;

-- name: ListStaleFilesInFolders :many
-- Files modified before @before in folders named @folder, in repositories
-- of the given formats.
SELECT f.repo_key, f.path, f.name
FROM items d
JOIN repositories r ON r.key = d.repo_key AND r.format IN (SELECT value FROM json_each(CAST(@formats AS TEXT)))
JOIN items f ON f.repo_key = d.repo_key
    AND f.path = CASE WHEN d.path = '.' THEN d.name ELSE d.path || '/' || d.name END
WHERE d.type = 'folder' AND d.name = @folder AND f.type = 'file' AND f.modified < @before
ORDER BY f.repo_key, f.path, f.name
LIMIT @max;
