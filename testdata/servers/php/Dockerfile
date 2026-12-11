# PHP 7.4 (the agent's minimum) under Apache, running as hoist (uid 1000,
# like the FTP and SFTP users) on the www folder it shares with the ftps
# and sftp containers. Port 80 runs PHP, port 81 serves .php as text.
# /opt/laravel is a Laravel 8.83.29 app (the last major for PHP 7.4) with SQLite.
# Its old dependencies have security advisories; the test container only
# listens on loopback, so composer may install them.
FROM composer:2 AS laravel
ENV COMPOSER_NO_SECURITY_BLOCKING=1
RUN composer create-project --no-install --no-scripts --no-interaction laravel/laravel:v8.6.12 /laravel \
 && cd /laravel && composer config platform.php 7.4.33 && composer require --no-update laravel/framework:8.83.29 \
 && php -r '$j = json_decode(file_get_contents("composer.json"), true); unset($j["require-dev"]); file_put_contents("composer.json", json_encode($j, JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES));' \
 && composer update --no-dev --no-interaction --prefer-dist --no-scripts --no-progress

FROM php:7.4-apache
COPY --from=laravel /laravel /opt/laravel
COPY hoist.conf /etc/apache2/conf-enabled/hoist.conf
RUN docker-php-ext-enable opcache \
 && useradd -u 1000 -m -d /home/hoist -s /usr/sbin/nologin hoist \
 && mkdir -p /home/hoist/www && chown hoist:hoist /home/hoist/www \
 && sed -ri 's!/var/www/html!/home/hoist/www!' /etc/apache2/sites-available/000-default.conf \
 && a2enmod rewrite \
 && cd /opt/laravel && cp .env.example .env \
 && sed -ri 's/^APP_ENV=.*/APP_ENV=staging/; s/^DB_CONNECTION=.*/DB_CONNECTION=sqlite/; /^DB_(HOST|PORT|DATABASE|USERNAME|PASSWORD)=/d' .env \
 && touch database/database.sqlite \
 && php artisan key:generate && php artisan package:discover \
 && chown -R hoist:hoist /opt/laravel
ENV APACHE_RUN_USER=hoist APACHE_RUN_GROUP=hoist
