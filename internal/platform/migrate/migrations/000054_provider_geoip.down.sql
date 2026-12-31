-- Remove the GeoIP provider config row.
DELETE FROM config_entries WHERE scope = 'global' AND key = 'provider.geoip';
