-- A small OpenCode 2 database with a branch and a separate child.
CREATE TABLE session_v2 (
 id TEXT PRIMARY KEY, project_id TEXT, parent_id TEXT, directory TEXT, title TEXT,
 fork_session_id TEXT, fork_boundary TEXT, model TEXT, metadata TEXT,
 time_created INTEGER, time_updated INTEGER,
 cost REAL DEFAULT 0, tokens_input INTEGER DEFAULT 0, tokens_output INTEGER DEFAULT 0,
 tokens_reasoning INTEGER DEFAULT 0, tokens_cache_read INTEGER DEFAULT 0, tokens_cache_write INTEGER DEFAULT 0
);
CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT, type TEXT, seq INTEGER, data TEXT);
CREATE TABLE session_part (message_id TEXT, session_id TEXT, ordinal INTEGER, type TEXT, data TEXT);
CREATE TABLE blob (hash TEXT PRIMARY KEY, data BLOB);

INSERT INTO session_v2 (id,project_id,directory,title,time_created,time_updated,model,metadata) VALUES
 ('ses_parent','local','/work','Reading',1000,1050,'{"id":"beta","providerID":"local"}','{"public":"visible","$opencode_experimental_cwd":"internal"}');
INSERT INTO session_v2 (id,project_id,parent_id,directory,title,time_created,time_updated) VALUES
 ('ses_child','local','ses_parent','/work','A child',1020,1040);
INSERT INTO session_v2 (id,project_id,directory,title,time_created,time_updated,fork_session_id,fork_boundary) VALUES
 ('ses_fork','local','/side','A fork',1100,1150,'ses_parent','{"type":"through","messageID":"msg_b"}');

-- Insertion order, message IDs and timestamps all differ from sequence order.
INSERT INTO session_message VALUES
 ('msg_b','ses_parent','assistant',8,'{"time":{"created":1040},"model":{"providerID":"local","id":"beta"},"agent":"build","content":[],"tokens":{"input":14,"output":7,"reasoning":2}}'),
 ('msg_z','ses_parent','user',3,'{"time":{"created":1010},"text":"Where is the file?"}'),
 ('msg_a','ses_parent','model-switched',6,'{"time":{"created":1041},"model":{"providerID":"local","id":"beta"}}'),
 ('msg_child','ses_child','assistant',2,'{"time":{"created":1030},"model":{"providerID":"local","id":"small"},"agent":"explore","content":[{"type":"text","text":"child response"}],"tokens":{"input":5,"output":2}}'),
 ('msg_copy_3','ses_fork','user',3,'{"time":{"created":1010},"text":"Where is the file?"}'),
 ('msg_copy_8','ses_fork','assistant',8,'{"time":{"created":1040},"model":{"providerID":"local","id":"beta"},"agent":"build","content":[{"type":"text","text":"Found it"}],"tokens":{"input":14,"output":7,"reasoning":2}}'),
 ('msg_fork_notice_ses_fork','ses_fork','synthetic',10,'{"time":{"created":1102},"text":"copied history"}'),
 ('msg_v','ses_fork','user',12,'{"time":{"created":1110},"text":"Try a different file."}'),
 ('msg_w','ses_fork','assistant',13,'{"time":{"created":1140},"model":{"providerID":"local","id":"alpha"},"agent":"build","content":[{"type":"text","text":"Okay"}],"tokens":{"input":2,"output":1}}');
INSERT INTO session_part VALUES
 ('msg_b','ses_parent',1,'text','{"type":"text","text":"Found it"}'),
 ('msg_b','ses_parent',0,'tool','{"type":"tool","id":"call_read","name":"read","state":{"status":"completed","input":{"path":"example.txt"},"content":[{"type":"text","text":"sample"}]}}');
