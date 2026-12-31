-- What SQLAlchemy's create_all gave an empty database, and what this backend has added since (schema.go: added)
CREATE TABLE users (
	id INTEGER NOT NULL PRIMARY KEY AUTOINCREMENT,
	name VARCHAR(50) NOT NULL,
	is_admin BOOLEAN NOT NULL,
	email VARCHAR(200),
	wants_reminders BOOLEAN NOT NULL,
	hub_id INTEGER,
	is_active BOOLEAN NOT NULL,
	email_from_hub BOOLEAN NOT NULL,
	theme VARCHAR(20),
	created_at DATETIME NOT NULL,
	last_reminder_sent_at DATETIME,
	UNIQUE (name),
	UNIQUE (hub_id)
);
CREATE TABLE settings (
	id INTEGER NOT NULL,
	followup_days INTEGER NOT NULL,
	reminder_time VARCHAR(5) NOT NULL,
	inbound_address VARCHAR(200) NOT NULL,
	last_reminder_date VARCHAR(10),
	last_reminder_attempt_at DATETIME,
	last_reminder_sent_at DATETIME,
	last_reminder_error TEXT,
	last_inbound_at DATETIME,
	last_inbound_error TEXT,
	PRIMARY KEY (id)
);
CREATE TABLE applications (
	id INTEGER NOT NULL,
	company VARCHAR(200) NOT NULL,
	position VARCHAR(200) NOT NULL,
	location VARCHAR(200) NOT NULL,
	contact_name VARCHAR(200) NOT NULL,
	contact_email VARCHAR(200) NOT NULL,
	contact_phone VARCHAR(50) NOT NULL,
	posting_url VARCHAR(500) NOT NULL,
	channel VARCHAR(20) NOT NULL,
	notes TEXT NOT NULL,
	mail_tag VARCHAR(8) NOT NULL,
	archived BOOLEAN NOT NULL,
	created_at DATETIME NOT NULL,
	created_by INTEGER,
	snoozed_until DATE,
	PRIMARY KEY (id),
	UNIQUE (mail_tag),
	FOREIGN KEY(created_by) REFERENCES users (id) ON DELETE SET NULL
);
CREATE TABLE documents (
	id INTEGER NOT NULL,
	category VARCHAR(20) NOT NULL,
	title VARCHAR(200) NOT NULL,
	issued_on DATE,
	note TEXT NOT NULL,
	outdated BOOLEAN NOT NULL,
	in_dossier BOOLEAN NOT NULL,
	position INTEGER NOT NULL,
	filename VARCHAR(300) NOT NULL,
	path VARCHAR(500) NOT NULL,
	content_type VARCHAR(200) NOT NULL,
	size INTEGER NOT NULL,
	created_by INTEGER,
	created_at DATETIME NOT NULL,
	PRIMARY KEY (id),
	FOREIGN KEY(created_by) REFERENCES users (id) ON DELETE SET NULL
);
CREATE TABLE emails (
	id INTEGER NOT NULL,
	message_id VARCHAR(500) NOT NULL,
	from_addr VARCHAR(200) NOT NULL,
	to_addrs TEXT NOT NULL,
	subject VARCHAR(500) NOT NULL,
	body_text TEXT NOT NULL,
	received_at DATETIME NOT NULL,
	raw_path VARCHAR(500),
	application_id INTEGER,
	parse_error TEXT,
	dismissed BOOLEAN NOT NULL,
	created_at DATETIME NOT NULL,
	PRIMARY KEY (id),
	UNIQUE (message_id),
	FOREIGN KEY(application_id) REFERENCES applications (id) ON DELETE CASCADE
);
CREATE TABLE suggestions (
	id INTEGER NOT NULL,
	url VARCHAR(500) NOT NULL,
	url_key VARCHAR(500) NOT NULL,
	company VARCHAR(200) NOT NULL,
	position VARCHAR(200) NOT NULL,
	location VARCHAR(200) NOT NULL,
	deadline DATE,
	note TEXT NOT NULL,
	status VARCHAR(20) NOT NULL,
	decline_reason TEXT NOT NULL,
	application_id INTEGER,
	source VARCHAR(10) NOT NULL,
	created_by INTEGER,
	created_at DATETIME NOT NULL,
	decided_by INTEGER,
	decided_at DATETIME,
	PRIMARY KEY (id),
	FOREIGN KEY(application_id) REFERENCES applications (id) ON DELETE SET NULL,
	FOREIGN KEY(created_by) REFERENCES users (id) ON DELETE SET NULL,
	FOREIGN KEY(decided_by) REFERENCES users (id) ON DELETE SET NULL
);
CREATE INDEX ix_suggestions_url_key ON suggestions (url_key);
CREATE TABLE events (
	id INTEGER NOT NULL,
	application_id INTEGER NOT NULL,
	occurred_at DATETIME NOT NULL,
	type VARCHAR(20) NOT NULL,
	note TEXT NOT NULL,
	created_by INTEGER,
	email_id INTEGER,
	created_at DATETIME NOT NULL,
	PRIMARY KEY (id),
	FOREIGN KEY(application_id) REFERENCES applications (id) ON DELETE CASCADE,
	FOREIGN KEY(created_by) REFERENCES users (id) ON DELETE SET NULL,
	FOREIGN KEY(email_id) REFERENCES emails (id) ON DELETE SET NULL
);
CREATE TABLE attachments (
	id INTEGER NOT NULL,
	event_id INTEGER,
	email_id INTEGER,
	filename VARCHAR(300) NOT NULL,
	path VARCHAR(500) NOT NULL,
	content_type VARCHAR(200) NOT NULL,
	size INTEGER NOT NULL,
	created_at DATETIME NOT NULL,
	PRIMARY KEY (id),
	FOREIGN KEY(event_id) REFERENCES events (id) ON DELETE CASCADE,
	FOREIGN KEY(email_id) REFERENCES emails (id) ON DELETE CASCADE
);
